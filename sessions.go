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
	Title      string // /rename title, else Claude's ai-title (from the opening prompts), else first prompt
	Named      bool   // Title was set by the user with /rename
	CWD        string // where the session started; resume must run here
	LastCWD    string // latest cwd seen (shell cd's move it); display only
	Branch     string
	Started    time.Time
	Updated    time.Time
	Prompts    []string
	Replies    []string // Claude's text after Prompts[i], until the next prompt
	Tools      []string // files read/edited and commands run after Prompts[i], one per line
	LastReply  string

	mem    *Mem    // claude-mem data (LoadMem); unexported so the gob cache skips it
	topics []Topic // nil = one topic (splitTopics); set by the UI goroutine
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
	Type  string          `json:"type"`
	Text  string          `json:"text"`
	Name  string          `json:"name"`  // tool_use
	Input json.RawMessage `json:"input"` // tool_use
}

// Per exchange, what is kept for search: Claude's words in full up to
// maxReply, and each tool target (path, command) clipped to maxToolArg.
const (
	maxReply   = 12000
	maxToolArg = 300
)

// toolTargets returns what a tool_use block touched: file paths for file
// tools, the command for Bash, the pattern for searches, the URL for fetches.
func toolTargets(content json.RawMessage) []string {
	content = bytes.TrimSpace(content)
	if len(content) == 0 || content[0] != '[' {
		return nil
	}
	var blocks []block
	if json.Unmarshal(content, &blocks) != nil {
		return nil
	}
	var out []string
	for _, b := range blocks {
		if b.Type != "tool_use" || len(b.Input) == 0 {
			continue
		}
		var in struct {
			FilePath     string `json:"file_path"`
			NotebookPath string `json:"notebook_path"`
			Path         string `json:"path"`
			Command      string `json:"command"`
			Pattern      string `json:"pattern"`
			URL          string `json:"url"`
		}
		if json.Unmarshal(b.Input, &in) != nil {
			continue
		}
		for _, v := range []string{in.FilePath, in.NotebookPath, in.Command, in.URL} {
			if v = oneLine(v); v != "" {
				out = append(out, clip(shortPath(v), maxToolArg))
			}
		}
		if in.Pattern != "" {
			p := in.Pattern
			if in.Path != "" {
				p += " in " + shortPath(in.Path)
			}
			out = append(out, clip(oneLine(p), maxToolArg))
		}
	}
	return out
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
					if l.CWD != "" {
						if s.CWD == "" {
							s.CWD = l.CWD
						}
						s.LastCWD = l.CWD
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
							s.Replies = append(s.Replies, "")
							s.Tools = append(s.Tools, "")
						}
						break
					}
					n := len(s.Prompts) - 1
					if t := strings.TrimSpace(text); t != "" {
						s.LastReply = t
						if n >= 0 && len(s.Replies[n]) < maxReply {
							r := s.Replies[n]
							if r != "" {
								r += "\n"
							}
							s.Replies[n] = clip(r+t, maxReply)
						}
					}
					if n >= 0 {
						if ts := toolTargets(l.Message.Content); len(ts) > 0 {
							t := s.Tools[n]
							if t != "" {
								t += "\n"
							}
							s.Tools[n] = t + strings.Join(ts, "\n")
						}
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
		s.Title, s.Named = customTitle, true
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

// ScanOptions controls which session files are loaded.
type ScanOptions struct {
	Since          time.Time
	IncludeHidden  bool     // include noise projects (e.g. claude-mem observer)
	HiddenProjects []string // substrings of project dir names to skip
	Index          *Index   // parse cache; nil = always parse
	Keep           Pins     // session ids loaded whatever their age (pinned)
}

// Scan loads sessions from every profile's projects dir, newest first.
func Scan(profiles []Profile, opt ScanOptions) []*Session {
	type job struct {
		p       Profile
		path    string
		isAgy   bool
		agyID   string
		agyMeta agyMeta
	}
	var jobs []job
	seen := map[string]bool{}
	var dirs []string
	var extra []*Session
	for _, p := range profiles {
		if isOpencodeProfile(p) {
			extra = append(extra, loadOpencodeSessions(p, opt)...)
			continue
		}
		if isAgyProfile(p) {
			meta := loadAgyMeta(p.Dir)
			brainDir := filepath.Join(p.Dir, "brain")
			dirs = append(dirs, brainDir+string(filepath.Separator))
			files, _ := filepath.Glob(filepath.Join(brainDir, "*", ".system_generated", "logs", "transcript.jsonl"))
			for _, f := range files {
				seen[f] = true
				rel, err := filepath.Rel(brainDir, f)
				if err != nil {
					continue
				}
				id := strings.SplitN(rel, string(filepath.Separator), 2)[0]
				m := meta[id]
				if m.IsSubagent {
					continue
				}
				jobs = append(jobs, job{p: p, path: f, isAgy: true, agyID: id, agyMeta: m})
			}
			continue
		}
		dirs = append(dirs, filepath.Join(p.Dir, "projects")+string(filepath.Separator))
		files, _ := filepath.Glob(filepath.Join(p.Dir, "projects", "*", "*.jsonl"))
		for _, f := range files {
			seen[f] = true
			if !opt.IncludeHidden && hiddenProject(f, opt.HiddenProjects) {
				continue
			}
			jobs = append(jobs, job{p: p, path: f}) // stat in the workers: thousands of files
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
				fi, err := os.Stat(j.path)
				id := strings.TrimSuffix(filepath.Base(j.path), ".jsonl")
				if j.isAgy {
					id = j.agyID
				}
				_, keep := opt.Keep[id]
				if err != nil || fi.ModTime().Before(opt.Since) && !keep {
					continue
				}
				mod, size := fi.ModTime(), fi.Size()
				s := opt.Index.lookup(j.path, size, mod)
				if s == nil {
					f, err := os.Open(j.path)
					if err != nil {
						continue
					}
					if j.isAgy {
						s, err = parseAgySession(f)
					} else {
						s, err = parseSession(f)
					}
					f.Close()
					if err != nil {
						continue
					}
					s.ID = id
					if s.Updated.IsZero() || mod.After(s.Updated) {
						s.Updated = mod
					}
					s.Path = j.path
					opt.Index.put(j.path, size, mod, s)
				}
				if j.isAgy {
					if j.agyMeta.Title != "" && !s.Named {
						s.Title = j.agyMeta.Title
					}
					if j.agyMeta.CWD != "" && s.CWD == "" {
						s.CWD = j.agyMeta.CWD
					}
					if j.agyMeta.LastModified.After(s.Updated) {
						s.Updated = j.agyMeta.LastModified
					}
				}
				if len(s.Prompts) == 0 {
					continue
				}
				s.Profile, s.ProfileDir, s.Path = j.p.Name, j.p.Dir, j.path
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
	res = append(res, extra...)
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
