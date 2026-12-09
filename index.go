package main

import (
	"encoding/gob"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// indexVersion bumps when the cached Session shape or parse rules change.
const indexVersion = 5 // 2: aichat summaries removed; 3: Session.Named; 4: Replies, Tools; 5: LastCWD

// Index is csess's on-disk cache: parsed sessions keyed by jsonl path,
// reused while the file's size and mtime are unchanged.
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
func (ix *Index) lookup(path string, size int64, mod time.Time) *Session {
	if ix == nil {
		return nil
	}
	ix.mu.Lock()
	defer ix.mu.Unlock()
	e := ix.entries[path]
	if e == nil || e.S == nil || e.Size != size || e.ModNano != mod.UnixNano() {
		return nil
	}
	c := *e.S
	return &c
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
