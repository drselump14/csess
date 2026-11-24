package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// Profile is a Claude Code config dir (CLAUDE_CONFIG_DIR value).
type Profile struct {
	Name string
	Dir  string
}

// Session is one resumable Claude Code conversation.
type Session struct {
	ID         string
	Profile    string
	ProfileDir string
	Path       string
	Title      string
	CWD        string
	Branch     string
	Started    time.Time
	Updated    time.Time
	Prompts    []string
	LastReply  string

	// AI index (csess -index); SummaryPrompts = len(Prompts) when summarized
	Summary        string
	Keywords       string
	SummaryPrompts int

	haystack string // lowercased search text
}

type rawLine struct {
	Type        string `json:"type"`
	IsMeta      bool   `json:"isMeta"`
	IsSidechain bool   `json:"isSidechain"`
	CWD         string `json:"cwd"`
	GitBranch   string `json:"gitBranch"`
	Timestamp   string `json:"timestamp"`
	AITitle     string `json:"aiTitle"`
	CustomTitle string `json:"customTitle"`
	Summary     string `json:"summary"`
	Message     *struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`
}

type block struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

var interesting = [][]byte{
	[]byte(`"type":"user"`),
	[]byte(`"type":"assistant"`),
	[]byte(`"type":"ai-title"`),
	[]byte(`"type":"custom-title"`),
	[]byte(`"type":"summary"`),
}

func isInteresting(b []byte) bool {
	for _, k := range interesting {
		if bytes.Contains(b, k) {
			return true
		}
	}
	return false
}

// contentText returns joined text blocks and whether a tool_result block was present.
func contentText(raw json.RawMessage) (string, bool) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return "", false
	}
	if raw[0] == '"' {
		var s string
		_ = json.Unmarshal(raw, &s)
		return s, false
	}
	var blocks []block
	if err := json.Unmarshal(raw, &blocks); err != nil {
		return "", false
	}
	var parts []string
	tool := false
	for _, b := range blocks {
		switch b.Type {
		case "text":
			parts = append(parts, b.Text)
		case "tool_result":
			tool = true
		}
	}
	return strings.Join(parts, "\n"), tool
}

var (
	reCmdName = regexp.MustCompile(`<command-name>\s*(.*?)\s*</command-name>`)
	reCmdArgs = regexp.MustCompile(`(?s)<command-args>(.*?)</command-args>`)
)

// cleanPrompt turns a raw user message into display text, or "" to skip it.
func cleanPrompt(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if m := reCmdName.FindStringSubmatch(s); m != nil {
		name := m[1]
		if !strings.HasPrefix(name, "/") {
			name = "/" + name
		}
		if a := reCmdArgs.FindStringSubmatch(s); a != nil && strings.TrimSpace(a[1]) != "" {
			return name + " " + strings.TrimSpace(a[1])
		}
		return name
	}
	for _, p := range []string{
		"<local-command-stdout>", "<local-command-stderr>", "<local-command-caveat>",
		"<system-reminder>", "<command-message>", "<task-notification>",
		"[Request interrupted by user", "Caveat:",
	} {
		if strings.HasPrefix(s, p) {
			return ""
		}
	}
	return s
}

// parseSession reads one session jsonl file.
func parseSession(r io.Reader) (*Session, error) {
	s := &Session{}
	var summary, aiTitle, customTitle string
	br := bufio.NewReaderSize(r, 1<<20)
	for {
		b, err := br.ReadBytes('\n')
		if len(b) > 0 && isInteresting(b) {
			var l rawLine
			if json.Unmarshal(b, &l) == nil && !l.IsSidechain {
				switch l.Type {
				case "ai-title":
					if l.AITitle != "" {
						aiTitle = l.AITitle
					}
				case "custom-title":
					if l.CustomTitle != "" {
						customTitle = l.CustomTitle
					}
				case "summary":
					if l.Summary != "" {
						summary = l.Summary
					}
				case "user", "assistant":
					if t, e := time.Parse(time.RFC3339Nano, l.Timestamp); e == nil {
						if s.Started.IsZero() {
							s.Started = t
						}
						s.Updated = t
					}
					if s.CWD == "" && l.CWD != "" {
						s.CWD = l.CWD
					}
					if l.GitBranch != "" && l.GitBranch != "HEAD" {
						s.Branch = l.GitBranch
					}
					if l.Message == nil {
						break
					}
					text, tool := contentText(l.Message.Content)
					if l.Type == "user" {
						if l.IsMeta || tool {
							break
						}
						if p := cleanPrompt(text); p != "" {
							s.Prompts = append(s.Prompts, p)
						}
					} else if t := strings.TrimSpace(text); t != "" {
						s.LastReply = t
					}
				}
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, err
		}
	}
	switch {
	case customTitle != "":
		s.Title = customTitle
	case aiTitle != "":
		s.Title = aiTitle
	case summary != "":
		s.Title = summary
	case len(s.Prompts) > 0:
		s.Title = firstLine(s.Prompts[0], 80)
	}
	return s, nil
}

func firstLine(s string, max int) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	r := []rune(s)
	if len(r) > max {
		return string(r[:max-1]) + "…"
	}
	return s
}

func (s *Session) buildHaystack() {
	var b strings.Builder
	for _, x := range []string{s.Title, s.Profile, s.CWD, s.Branch, s.ID, s.Summary, s.Keywords} {
		b.WriteString(x)
		b.WriteByte('\n')
	}
	for _, p := range s.Prompts {
		b.WriteString(p)
		b.WriteByte('\n')
	}
	s.haystack = strings.ToLower(b.String())
}

// ScanOptions controls which session files are loaded.
type ScanOptions struct {
	Since          time.Time
	IncludeHidden  bool     // include noise projects (e.g. claude-mem observer)
	HiddenProjects []string // substrings of project dir names to skip
	Index          *Index   // parse cache; nil = always parse
}

// Scan loads sessions from every profile's projects dir, newest first.
func Scan(profiles []Profile, opt ScanOptions) []*Session {
	type job struct {
		p    Profile
		path string
		mod  time.Time
		size int64
	}
	var jobs []job
	seen := map[string]bool{}
	var dirs []string
	for _, p := range profiles {
		dirs = append(dirs, filepath.Join(p.Dir, "projects")+string(filepath.Separator))
		files, _ := filepath.Glob(filepath.Join(p.Dir, "projects", "*", "*.jsonl"))
		for _, f := range files {
			seen[f] = true
			if !opt.IncludeHidden && hiddenProject(f, opt.HiddenProjects) {
				continue
			}
			fi, err := os.Stat(f)
			if err != nil || fi.ModTime().Before(opt.Since) {
				continue
			}
			jobs = append(jobs, job{p, f, fi.ModTime(), fi.Size()})
		}
	}
	opt.Index.prune(dirs, seen)

	out := make([]*Session, len(jobs))
	ch := make(chan int)
	var wg sync.WaitGroup
	for w := 0; w < 8; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range ch {
				j := jobs[i]
				s, old := opt.Index.lookup(j.path, j.size, j.mod)
				if s == nil {
					f, err := os.Open(j.path)
					if err != nil {
						continue
					}
					s, err = parseSession(f)
					f.Close()
					if err != nil {
						continue
					}
					s.ID = strings.TrimSuffix(filepath.Base(j.path), ".jsonl")
					if s.Updated.IsZero() || j.mod.After(s.Updated) {
						s.Updated = j.mod
					}
					if old != nil { // keep summary; NeedsSummary flags it if prompts grew
						s.Summary, s.Keywords, s.SummaryPrompts = old.Summary, old.Keywords, old.SummaryPrompts
					}
					s.Path = j.path
					opt.Index.put(j.path, j.size, j.mod, s)
				}
				if len(s.Prompts) == 0 {
					continue
				}
				s.Profile, s.ProfileDir, s.Path = j.p.Name, j.p.Dir, j.path
				s.buildHaystack()
				out[i] = s
			}
		}()
	}
	for i := range jobs {
		ch <- i
	}
	close(ch)
	wg.Wait()

	res := out[:0]
	for _, s := range out {
		if s != nil {
			res = append(res, s)
		}
	}
	sort.Slice(res, func(a, b int) bool { return res[a].Updated.After(res[b].Updated) })
	return res
}

func hiddenProject(path string, hidden []string) bool {
	proj := filepath.Base(filepath.Dir(path))
	for _, h := range hidden {
		if strings.Contains(proj, h) {
			return true
		}
	}
	return false
}

// Matches reports whether every whitespace-separated term occurs in the session.
func (s *Session) Matches(query string) bool {
	for _, t := range strings.Fields(strings.ToLower(query)) {
		if !strings.Contains(s.haystack, t) {
			return false
		}
	}
	return true
}
