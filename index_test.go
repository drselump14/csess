package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeSession(t *testing.T, dir, id, body string) string {
	t.Helper()
	p := filepath.Join(dir, "projects", "-tmp-proj")
	os.MkdirAll(p, 0o755)
	f := filepath.Join(p, id+".jsonl")
	if err := os.WriteFile(f, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return f
}

func TestIndexCacheRoundTrip(t *testing.T) {
	dir := t.TempDir()
	prof := []Profile{{"work", filepath.Join(dir, "w")}}
	f := writeSession(t, prof[0].Dir, "s1", sample)
	ixPath := filepath.Join(dir, "cache", "index.gob")

	ix := LoadIndex(ixPath)
	ss := Scan(prof, ScanOptions{Index: ix})
	if len(ss) != 1 || !ix.dirty {
		t.Fatalf("first scan: %d sessions dirty=%v", len(ss), ix.dirty)
	}
	ss[0].Summary, ss[0].Keywords, ss[0].SummaryPrompts = "built a session TUI", "go, bubbletea", 2
	ix.setSummary(ss[0])
	if err := ix.Save(); err != nil {
		t.Fatal(err)
	}

	// reload: served from cache, summary searchable, file not re-parsed
	ix = LoadIndex(ixPath)
	ss = Scan(prof, ScanOptions{Index: ix})
	if len(ss) != 1 || ix.dirty {
		t.Fatalf("cached scan: %d sessions dirty=%v", len(ss), ix.dirty)
	}
	if !ss[0].Matches("bubbletea") || ss[0].NeedsSummary() {
		t.Fatalf("summary lost: %+v", ss[0])
	}

	// append a prompt: re-parsed, summary carried, flagged stale
	extra := "\n" + `{"type":"user","cwd":"/tmp/proj","timestamp":"2026-11-23T06:00:00Z","message":{"content":"add ai search"}}`
	os.WriteFile(f, []byte(sample+extra), 0o644)
	os.Chtimes(f, time.Now(), time.Now().Add(time.Second))
	ss = Scan(prof, ScanOptions{Index: ix})
	if len(ss[0].Prompts) != 3 || ss[0].Summary == "" || !ss[0].NeedsSummary() {
		t.Fatalf("changed file: prompts=%d summary=%q needs=%v", len(ss[0].Prompts), ss[0].Summary, ss[0].NeedsSummary())
	}

	// delete: pruned
	os.Remove(f)
	Scan(prof, ScanOptions{Index: ix})
	if len(ix.entries) != 0 {
		t.Fatalf("not pruned: %d", len(ix.entries))
	}
}

func TestLoadIndexBadFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "index.gob")
	os.WriteFile(p, []byte("garbage"), 0o644)
	if ix := LoadIndex(p); len(ix.entries) != 0 {
		t.Fatal("garbage should load empty")
	}
}

func TestBuildSummaries(t *testing.T) {
	orig := runAichat
	defer func() { runAichat = orig }()
	runAichat = func(_ context.Context, _ string, in string) (string, error) {
		if !strings.Contains(in, "[0] title: a") {
			t.Errorf("prompt missing session: %s", in)
		}
		return "```json\n[{\"i\":0,\"summary\":\"did A\",\"keywords\":\"x, y\"},{\"i\":9,\"summary\":\"bogus\"}]\n```", nil
	}
	ix := &Index{path: filepath.Join(t.TempDir(), "i.gob"), entries: map[string]*indexEntry{}}
	s := &Session{Title: "a", Path: "/p/a", Prompts: []string{"do a"}}
	done := &Session{Title: "b", Path: "/p/b", Prompts: []string{"b"}, Summary: "old", SummaryPrompts: 1}
	ix.put(s.Path, 1, time.Unix(1, 0), s)

	n, err := BuildSummaries(ix, []*Session{s, done}, "", io.Discard)
	if err != nil || n != 1 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	if s.Summary != "did A" || s.Keywords != "x, y" || s.NeedsSummary() || !s.Matches("did") {
		t.Fatalf("session not updated: %+v", s)
	}
	if ix.entries["/p/a"].S.Summary != "did A" {
		t.Fatal("index entry not updated")
	}
}

func TestAIPromptBudgetAndSummary(t *testing.T) {
	var ss []*Session
	for i := 0; i < 2000; i++ {
		ss = append(ss, &Session{Title: "t", Prompts: []string{strings.Repeat("p", 400)}})
	}
	ss[0].Summary, ss[0].Keywords, ss[0].SummaryPrompts = "fixed oauth loop", "oauth, go", 1
	p, n := buildAIPrompt("q", ss)
	if n >= 2000 || n < 100 || len(p) > aiMaxChars+2000 {
		t.Fatalf("budget: n=%d len=%d", n, len(p))
	}
	if !strings.Contains(p, "[0] t") || !strings.Contains(p, "  fixed oauth loop\n  keywords: oauth, go\n[1]") {
		t.Fatal("summary not used for entry 0")
	}
}
