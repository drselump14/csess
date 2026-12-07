package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCleanPrompt(t *testing.T) {
	cases := map[string]string{
		"  fix the bug ": "fix the bug",
		"<command-message>x</command-message>\n<command-name>/caveman</command-name>\n<command-args>ultra</command-args>": "/caveman ultra",
		"<command-name>clear</command-name><command-args></command-args>":                                               "/clear",
		"<local-command-stdout>ok</local-command-stdout>":                                                              "",
		"[Request interrupted by user]":                                                                                "",
		"<system-reminder>x</system-reminder>":                                                                         "",
	}
	for in, want := range cases {
		if got := cleanPrompt(in); got != want {
			t.Errorf("cleanPrompt(%q) = %q, want %q", in, got, want)
		}
	}
}

const sample = `{"type":"permission-mode","permissionMode":"auto","sessionId":"abc"}
{"type":"user","isSidechain":false,"cwd":"/tmp/proj","gitBranch":"main","timestamp":"2026-11-23T05:00:00.000Z","message":{"role":"user","content":"build a tui"}}
{"type":"assistant","isSidechain":false,"cwd":"/tmp/proj","timestamp":"2026-11-23T05:00:05.000Z","message":{"role":"assistant","content":[{"type":"text","text":"on it"},{"type":"tool_use","name":"Bash","input":{"command":"go mod init tui"}},{"type":"tool_use","name":"Edit","input":{"file_path":"/tmp/proj/main.go"}}]}}
{"type":"user","isSidechain":false,"cwd":"/tmp/proj","timestamp":"2026-11-23T05:00:06.000Z","message":{"role":"user","content":[{"type":"tool_result","content":"ok"}]}}
{"type":"user","isMeta":true,"cwd":"/tmp/proj","timestamp":"2026-11-23T05:00:07.000Z","message":{"role":"user","content":"Caveat: meta"}}
{"type":"user","isSidechain":true,"cwd":"/tmp/proj","timestamp":"2026-11-23T05:00:08.000Z","message":{"role":"user","content":"sidechain prompt"}}
{"type":"user","isSidechain":false,"cwd":"/tmp/proj","timestamp":"2026-11-23T05:01:00.000Z","message":{"role":"user","content":[{"type":"text","text":"add search"}]}}
{"type":"assistant","isSidechain":false,"timestamp":"2026-11-23T05:02:00.000Z","message":{"role":"assistant","content":[{"type":"text","text":"done, search works"}]}}
{"type":"ai-title","aiTitle":"Session search TUI","sessionId":"abc"}`

func TestParseSession(t *testing.T) {
	s, err := parseSession(strings.NewReader(sample))
	if err != nil {
		t.Fatal(err)
	}
	if s.Title != "Session search TUI" {
		t.Errorf("title = %q", s.Title)
	}
	if s.CWD != "/tmp/proj" || s.Branch != "main" {
		t.Errorf("cwd/branch = %q %q", s.CWD, s.Branch)
	}
	if got := strings.Join(s.Prompts, "|"); got != "build a tui|add search" {
		t.Errorf("prompts = %q", got)
	}
	if got := strings.Join(s.Replies, "|"); got != "on it|done, search works" {
		t.Errorf("replies = %q", got)
	}
	if s.Tools[0] != "go mod init tui\n/tmp/proj/main.go" || s.Tools[1] != "" {
		t.Errorf("tools = %q", s.Tools)
	}
	if s.LastReply != "done, search works" {
		t.Errorf("last reply = %q", s.LastReply)
	}
	if !s.Started.Equal(time.Date(2026, 11, 23, 5, 0, 0, 0, time.UTC)) {
		t.Errorf("started = %v", s.Started)
	}
}

func TestTitlePriority(t *testing.T) {
	in := sample + "\n" + `{"type":"custom-title","customTitle":"renamed","sessionId":"abc"}`
	s, _ := parseSession(strings.NewReader(in))
	if s.Title != "renamed" {
		t.Errorf("custom title should win, got %q", s.Title)
	}
	s, _ = parseSession(strings.NewReader(strings.SplitN(sample, "\n", 3)[1]))
	if s.Title != "build a tui" {
		t.Errorf("fallback title = %q", s.Title)
	}
}

func TestScanAndMatch(t *testing.T) {
	dir := t.TempDir()
	write := func(prof, proj, id, body string) {
		p := filepath.Join(dir, prof, "projects", proj)
		os.MkdirAll(p, 0o755)
		os.WriteFile(filepath.Join(p, id+".jsonl"), []byte(body), 0o644)
	}
	write("w", "-tmp-proj", "s1", sample)
	write("p", "-tmp-other", "s2", `{"type":"user","cwd":"/tmp/other","timestamp":"2026-11-22T01:00:00Z","message":{"content":"plan trip to kyoto"}}`)
	write("p", "-x-claude-mem-observer-sessions", "s3", sample)
	write("p", "-tmp-empty", "s4", `{"type":"mode","mode":"normal"}`)

	ss := Scan([]Profile{{"work", filepath.Join(dir, "w")}, {"personal", filepath.Join(dir, "p")}},
		ScanOptions{HiddenProjects: []string{"claude-mem-observer-sessions"}})
	if len(ss) != 2 {
		t.Fatalf("got %d sessions, want 2", len(ss))
	}
	byID := map[string]*Session{}
	for _, s := range ss {
		byID[s.ID] = s
	}
	if byID["s1"].Profile != "work" || byID["s2"].Profile != "personal" {
		t.Errorf("profiles wrong: %+v", byID)
	}
	e := NewEngine(ss)
	if got := e.Search("SEARCH tui", time.Now()); len(got) == 0 || got[0] != byID["s1"] {
		t.Error("s1 should rank first for its prompt terms")
	}
	if got := e.Search("personal kyoto", time.Now()); len(got) == 0 || got[0] != byID["s2"] {
		t.Error("s2 should match profile + prompt terms")
	}
}

func TestResumeCmdProfileEnv(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "/should/be/replaced")
	_, argv, env := resumeCmd(&Session{ID: "abc", ProfileDir: knownProfiles["work"]})
	if strings.Join(argv, " ") != "claude --resume abc" {
		t.Errorf("argv = %v", argv)
	}
	n := 0
	for _, e := range env {
		if strings.HasPrefix(e, "CLAUDE_CONFIG_DIR=") {
			n++
			if e != "CLAUDE_CONFIG_DIR="+knownProfiles["work"] {
				t.Errorf("env = %q", e)
			}
		}
	}
	if n != 1 {
		t.Errorf("want exactly one CLAUDE_CONFIG_DIR, got %d", n)
	}
	_, _, env = resumeCmd(&Session{ID: "abc", ProfileDir: knownProfiles["default"]})
	for _, e := range env {
		if strings.HasPrefix(e, "CLAUDE_CONFIG_DIR=") {
			t.Errorf("default profile must not set CLAUDE_CONFIG_DIR, got %q", e)
		}
	}
}
