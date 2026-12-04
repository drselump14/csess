package main

import (
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// newMemDB writes a minimal claude-mem db (the columns csess reads).
func newMemDB(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "claude-mem.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, q := range []string{
		`CREATE TABLE sdk_sessions (id INTEGER PRIMARY KEY, content_session_id TEXT, memory_session_id TEXT)`,
		`CREATE TABLE session_summaries (id INTEGER PRIMARY KEY, memory_session_id TEXT, request TEXT,
			investigated TEXT, learned TEXT, completed TEXT, next_steps TEXT, notes TEXT)`,
		`CREATE TABLE observations (id INTEGER PRIMARY KEY, memory_session_id TEXT, type TEXT,
			title TEXT, subtitle TEXT, facts TEXT)`,
		`INSERT INTO sdk_sessions VALUES (1, 'sess-a', 'mem-a'), (2, 'sess-b', NULL), (3, 'other', 'mem-x')`,
		`INSERT INTO session_summaries VALUES
			(1, 'mem-a', 'add kitty window', NULL, 'remote control is per process', 'first part', 'push it', NULL),
			(2, 'mem-a', NULL, NULL, NULL, 'added -open flag', NULL, NULL),
			(3, 'mem-x', 'unrelated', NULL, NULL, NULL, NULL, NULL)`,
		`INSERT INTO observations VALUES
			(1, 'mem-a', 'feature', 'Hyperkey binding moved', 'to hyper+P', '["shortcat conflict","alfred"]'),
			(2, 'mem-a', 'discovery', 'Plain facts', NULL, 'not json')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	return path
}

func TestLoadMem(t *testing.T) {
	a := &Session{ID: "sess-a", Title: "csess work", Updated: time.Now()}
	b := &Session{ID: "sess-b", Title: "no memory id"}
	c := &Session{ID: "sess-c", Title: "not in db"}
	n, err := LoadMem(newMemDB(t), []*Session{a, b, c})
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 || a.mem == nil || b.mem != nil || c.mem != nil {
		t.Fatalf("n=%d a=%v b=%v c=%v", n, a.mem, b.mem, c.mem)
	}
	if len(a.mem.Summaries) != 2 || len(a.mem.Obs) != 2 {
		t.Fatalf("got %d summaries, %d obs", len(a.mem.Summaries), len(a.mem.Obs))
	}
	l := a.mem.Latest()
	if l.Completed != "added -open flag" || l.Request != "add kitty window" || l.NextSteps != "push it" {
		t.Errorf("Latest = %+v", l)
	}
	if got := a.mem.Obs[0].Facts; len(got) != 2 || got[0] != "shortcat conflict" {
		t.Errorf("json facts = %q", got)
	}
	if got := a.mem.Obs[1].Facts; len(got) != 1 || got[0] != "not json" {
		t.Errorf("plain facts = %q", got)
	}

	// claude-mem text is searchable; prefix and summary words find sessions
	e := NewEngine([]*Session{b, a, c})
	for _, q := range []string{"shortcat", "remote control", "hyperk"} {
		if r := e.Search(q, time.Now()); len(r) == 0 || r[0] != a {
			t.Errorf("Search(%q) = %v, want sess-a first", q, r)
		}
	}

	p := freshPrompt(a)
	for _, want := range []string{"sess-a", "added -open flag", "push it", "[feature] Hyperkey binding moved"} {
		if !strings.Contains(p, want) {
			t.Errorf("freshPrompt missing %q:\n%s", want, p)
		}
	}
	_, argv, _ := sessionCmd(a, true)
	if len(argv) != 2 || argv[1] != p {
		t.Errorf("fresh argv = %q", argv)
	}
	if _, argv, _ := sessionCmd(b, true); argv[1] != "--resume" {
		t.Errorf("fresh without mem should resume, got %q", argv)
	}
}

func TestLoadMemMissingOrBroken(t *testing.T) {
	s := &Session{ID: "x"}
	if n, err := LoadMem(filepath.Join(t.TempDir(), "nope.db"), []*Session{s}); n != 0 || err != nil {
		t.Errorf("missing db: n=%d err=%v", n, err)
	}
	path := filepath.Join(t.TempDir(), "old.db")
	db, _ := sql.Open("sqlite", path)
	db.Exec(`CREATE TABLE sdk_sessions (id INTEGER PRIMARY KEY)`)
	db.Close()
	if _, err := LoadMem(path, []*Session{s}); err == nil || s.mem != nil {
		t.Errorf("changed schema: err=%v mem=%v", err, s.mem)
	}
}
