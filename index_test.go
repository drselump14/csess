package main

import (
	"os"
	"path/filepath"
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
	if err := ix.Save(); err != nil {
		t.Fatal(err)
	}

	// reload: served from cache, searchable, file not re-parsed
	ix = LoadIndex(ixPath)
	ss = Scan(prof, ScanOptions{Index: ix})
	if len(ss) != 1 || ix.dirty {
		t.Fatalf("cached scan: %d sessions dirty=%v", len(ss), ix.dirty)
	}
	if len(ss[0].Prompts) != 2 {
		t.Fatalf("cached session: %+v", ss[0])
	}

	// append a prompt: re-parsed
	extra := "\n" + `{"type":"user","cwd":"/tmp/proj","timestamp":"2026-11-23T06:00:00Z","message":{"content":"add ai search"}}`
	os.WriteFile(f, []byte(sample+extra), 0o644)
	os.Chtimes(f, time.Now(), time.Now().Add(time.Second))
	ss = Scan(prof, ScanOptions{Index: ix})
	if len(ss[0].Prompts) != 3 {
		t.Fatalf("changed file: prompts=%d", len(ss[0].Prompts))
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
