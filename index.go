package main

import (
	"context"
	"encoding/gob"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// indexVersion bumps when the cached Session shape or parse rules change.
const indexVersion = 1

// Index is csess's on-disk cache: parsed sessions keyed by jsonl path,
// reused while the file's size and mtime are unchanged, plus AI summaries.
type Index struct {
	path    string
	mu      sync.Mutex
	entries map[string]*indexEntry
	dirty   bool
}

type indexEntry struct {
	Size    int64
	ModNano int64
	S       *Session
}

type indexFile struct {
	Version int
	Entries map[string]*indexEntry
}

func defaultIndexPath() string {
	base := os.Getenv("XDG_CACHE_HOME")
	if base == "" {
		base = filepath.Join(home, ".cache")
	}
	return filepath.Join(base, "csess", "index.gob")
}

// LoadIndex reads the index at path; a missing or outdated file yields an empty one.
func LoadIndex(path string) *Index {
	ix := &Index{path: path, entries: map[string]*indexEntry{}}
	f, err := os.Open(path)
	if err != nil {
		return ix
	}
	defer f.Close()
	var data indexFile
	if gob.NewDecoder(f).Decode(&data) == nil && data.Version == indexVersion && data.Entries != nil {
		ix.entries = data.Entries
	}
	return ix
}

// Save writes the index atomically if anything changed.
func (ix *Index) Save() error {
	if ix == nil {
		return nil
	}
	ix.mu.Lock()
	defer ix.mu.Unlock()
	if !ix.dirty {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(ix.path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(ix.path), ".index-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := gob.NewEncoder(tmp).Encode(indexFile{Version: indexVersion, Entries: ix.entries}); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), ix.path); err != nil {
		return err
	}
	ix.dirty = false
	return nil
}

// lookup returns a copy of the cached session if the file is unchanged.
func (ix *Index) lookup(path string, size int64, mod time.Time) (*Session, *Session) {
	if ix == nil {
		return nil, nil
	}
	ix.mu.Lock()
	defer ix.mu.Unlock()
	e := ix.entries[path]
	if e == nil || e.S == nil {
		return nil, nil
	}
	if e.Size == size && e.ModNano == mod.UnixNano() {
		c := *e.S
		return &c, nil
	}
	return nil, e.S // stale: caller may carry its summary over
}

func (ix *Index) put(path string, size int64, mod time.Time, s *Session) {
	if ix == nil {
		return
	}
	c := *s
	ix.mu.Lock()
	ix.entries[path] = &indexEntry{Size: size, ModNano: mod.UnixNano(), S: &c}
	ix.dirty = true
	ix.mu.Unlock()
}

// setSummary records a summary on the cached entry for s.
func (ix *Index) setSummary(s *Session) {
	if ix == nil {
		return
	}
	ix.mu.Lock()
	defer ix.mu.Unlock()
	if e := ix.entries[s.Path]; e != nil && e.S != nil {
		e.S.Summary, e.S.Keywords, e.S.SummaryPrompts = s.Summary, s.Keywords, s.SummaryPrompts
		ix.dirty = true
	}
}

// prune drops entries under dirs whose file no longer exists.
func (ix *Index) prune(dirs []string, seen map[string]bool) {
	if ix == nil {
		return
	}
	ix.mu.Lock()
	defer ix.mu.Unlock()
	for p := range ix.entries {
		if seen[p] {
			continue
		}
		for _, d := range dirs {
			if strings.HasPrefix(p, d) {
				delete(ix.entries, p)
				ix.dirty = true
				break
			}
		}
	}
}

// NeedsSummary reports whether s has no summary or gained prompts since.
func (s *Session) NeedsSummary() bool {
	return s.Summary == "" || s.SummaryPrompts != len(s.Prompts)
}

const (
	summaryBatch    = 15
	summaryWorkers  = 4
	summaryInBudget = 1500 // runes of prompts per session sent for summarizing
	summaryTimeout  = 3 * time.Minute
)

// BuildSummaries asks aichat to summarize every session that needs it,
// saving the index after each batch so an interrupted run keeps its progress.
func BuildSummaries(ix *Index, ss []*Session, model string, log io.Writer) (done int, err error) {
	var todo []*Session
	for _, s := range ss {
		if s.NeedsSummary() {
			todo = append(todo, s)
		}
	}
	if len(todo) == 0 {
		fmt.Fprintln(log, "csess: index up to date")
		return 0, nil
	}
	fmt.Fprintf(log, "csess: summarizing %d sessions via aichat…\n", len(todo))

	batches := make(chan []*Session)
	var (
		mu    sync.Mutex
		errs  []error
		wg    sync.WaitGroup
		total = len(todo)
	)
	for w := 0; w < summaryWorkers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for b := range batches {
				n, e := summarizeBatch(model, b)
				for _, s := range b {
					if !s.NeedsSummary() {
						ix.setSummary(s)
						s.buildHaystack()
					}
				}
				saveErr := ix.Save()
				mu.Lock()
				done += n
				if e != nil {
					errs = append(errs, e)
				}
				if saveErr != nil {
					errs = append(errs, saveErr)
				}
				fmt.Fprintf(log, "\r  %d/%d", done, total)
				mu.Unlock()
			}
		}()
	}
	for i := 0; i < len(todo); i += summaryBatch {
		batches <- todo[i:min(i+summaryBatch, len(todo))]
	}
	close(batches)
	wg.Wait()
	fmt.Fprintln(log)
	if len(errs) > 0 {
		return done, fmt.Errorf("%d batch(es) failed, first: %w", len(errs), errs[0])
	}
	return done, nil
}

type summaryReply struct {
	I        int    `json:"i"`
	Summary  string `json:"summary"`
	Keywords string `json:"keywords"`
}

// summarizeBatch fills Summary/Keywords on b; returns how many got one.
func summarizeBatch(model string, b []*Session) (int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), summaryTimeout)
	defer cancel()
	out, err := runAichat(ctx, model, buildSummaryPrompt(b))
	if err != nil {
		return 0, err
	}
	replies, err := parseSummaryReply(out)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, r := range replies {
		if r.I < 0 || r.I >= len(b) || strings.TrimSpace(r.Summary) == "" {
			continue
		}
		s := b[r.I]
		s.Summary, s.Keywords, s.SummaryPrompts = oneLine(r.Summary), oneLine(r.Keywords), len(s.Prompts)
		n++
	}
	return n, nil
}

func buildSummaryPrompt(b []*Session) string {
	var sb strings.Builder
	sb.WriteString(`Summarize each Claude Code coding session below for a search index.
For each, write:
- summary: one sentence (max 25 words) saying what was worked on and the outcome.
- keywords: 5-12 comma-separated search terms (project, tools, libraries, file types, problem, domain).

Reply with ONLY a JSON array, one object per session:
[{"i": 0, "summary": "...", "keywords": "..."}, ...]
No prose, no code fences.

SESSIONS:
`)
	for i, s := range b {
		fmt.Fprintf(&sb, "\n[%d] title: %s | dir: %s", i, oneLine(s.Title), shortPath(s.CWD))
		if s.Branch != "" {
			fmt.Fprintf(&sb, " | branch: %s", s.Branch)
		}
		sb.WriteString("\nprompts:\n")
		budget := summaryInBudget
		for _, p := range s.Prompts {
			if budget <= 0 {
				break
			}
			p = clip(oneLine(p), min(budget, 400))
			budget -= len([]rune(p))
			fmt.Fprintf(&sb, "  - %s\n", p)
		}
		if s.LastReply != "" {
			fmt.Fprintf(&sb, "last reply: %s\n", clip(oneLine(s.LastReply), 300))
		}
	}
	return sb.String()
}

func parseSummaryReply(out string) ([]summaryReply, error) {
	i, j := strings.Index(out, "["), strings.LastIndex(out, "]")
	if i < 0 || j <= i {
		return nil, fmt.Errorf("unexpected aichat reply: %s", firstLine(strings.TrimSpace(out), 80))
	}
	var r []summaryReply
	if err := json.Unmarshal([]byte(out[i:j+1]), &r); err != nil {
		return nil, errors.New("aichat reply is not valid JSON")
	}
	return r, nil
}
