package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRenameSessionLikeClaude(t *testing.T) {
	path := filepath.Join(t.TempDir(), "abc.jsonl")
	// last line without newline: rename must start a fresh line
	os.WriteFile(path, []byte(`{"type":"ai-title","aiTitle":"old"}`+"\n"+`{"type":"user","message":{"content":"hello there"},"timestamp":"2026-12-01T00:00:00Z"}`), 0o644)
	old := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	os.Chtimes(path, old, old)

	if err := renameSession(path, "abc", "  New\n name "); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	if !strings.HasSuffix(string(b), "}\n"+`{"customTitle":"New name","sessionId":"abc","type":"custom-title"}`+"\n") {
		t.Errorf("file tail:\n%s", b)
	}
	f, _ := os.Open(path)
	s, err := parseSession(f)
	f.Close()
	if err != nil || s.Title != "New name" || !s.Named {
		t.Errorf("parsed title %q named %v err %v", s.Title, s.Named, err)
	}
	if fi, _ := os.Stat(path); !fi.ModTime().Equal(old) {
		t.Errorf("mtime changed to %v", fi.ModTime())
	}
	if renameSession(path, "abc", "  ") == nil {
		t.Error("empty title should fail")
	}
}

func TestPinSubcommands(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CSESS_PINS", filepath.Join(dir, "pins.json"))
	proj := filepath.Join(dir, "prof", "projects", "-x")
	os.MkdirAll(proj, 0o755)
	os.WriteFile(filepath.Join(proj, "s1.jsonl"), []byte(`{"type":"user","message":{"content":"first prompt"},"timestamp":"2026-12-01T00:00:00Z"}`+"\n"), 0o644)
	saved := knownProfiles
	knownProfiles = map[string]string{"t": filepath.Join(dir, "prof")}
	defer func() { knownProfiles = saved }()

	var out bytes.Buffer
	run := func(args ...string) error {
		ok, err := runSubcommand(args, &out)
		if !ok {
			t.Fatalf("%v not a subcommand", args)
		}
		return err
	}
	if err := run("pin", "-title", "My pin", "s1"); err != nil {
		t.Fatal(err)
	}
	if _, ok := LoadPins(defaultPinsPath())["s1"]; !ok {
		t.Error("s1 not pinned")
	}
	out.Reset()
	run("pins")
	if !strings.Contains(out.String(), "s1  My pin") {
		t.Errorf("pins output %q", out.String())
	}
	if err := run("pin", "nope"); err == nil {
		t.Error("unknown session should fail")
	}
	if err := run("pin", "../x"); err == nil {
		t.Error("path-like id should fail")
	}
	run("unpin", "s1")
	if len(LoadPins(defaultPinsPath())) != 0 {
		t.Error("unpin left pins")
	}
	if ok, _ := runSubcommand([]string{"-days", "3"}, &out); ok {
		t.Error("flags are not a subcommand")
	}
}

func TestPinnedFirst(t *testing.T) {
	a, b, c := &Session{ID: "a"}, &Session{ID: "b"}, &Session{ID: "c"}
	now := time.Now()
	pins := Pins{"c": now.Add(-time.Hour), "b": now}
	got := pinnedFirst([]*Session{a, b, c}, pins, true)
	if got[0] != b || got[1] != c || got[2] != a {
		t.Errorf("by pin time: order %s%s%s", got[0].ID, got[1].ID, got[2].ID)
	}
	// search results: pinned hits go first but keep their relevance order
	got = pinnedFirst([]*Session{a, c, b}, pins, false)
	if got[0] != c || got[1] != b || got[2] != a {
		t.Errorf("by relevance: order %s%s%s", got[0].ID, got[1].ID, got[2].ID)
	}
}
