package main

import (
	"database/sql"
	"encoding/gob"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"

	_ "modernc.org/sqlite"
)

// claude-mem (https://github.com/thedotmack/claude-mem) records compressed
// summaries and observations of every Claude Code session in a SQLite db.
// csess reads it read-only to enrich search and the preview; it never writes.
// Its sdk_sessions.content_session_id is the transcript's session id.

// MemSummary is one claude-mem session summary (it writes one per prompt).
type MemSummary struct {
	Request, Investigated, Learned, Completed, NextSteps, Notes string
}

// MemObs is one claude-mem observation (a discovery, change, bugfix, ...).
type MemObs struct {
	Type, Title, Subtitle string
	Facts                 []string
}

// Mem is what claude-mem knows about a session, oldest entries first.
type Mem struct {
	Summaries []MemSummary
	Obs       []MemObs
}

// Latest returns the newest summary, with empty fields filled from older ones.
func (m *Mem) Latest() MemSummary {
	var out MemSummary
	for i := len(m.Summaries) - 1; i >= 0; i-- {
		s := m.Summaries[i]
		for _, p := range []struct {
			dst *string
			v   string
		}{
			{&out.Request, s.Request}, {&out.Investigated, s.Investigated}, {&out.Learned, s.Learned},
			{&out.Completed, s.Completed}, {&out.NextSteps, s.NextSteps}, {&out.Notes, s.Notes},
		} {
			if *p.dst == "" {
				*p.dst = strings.TrimSpace(p.v)
			}
		}
	}
	return out
}

// summaryText and obsText are the search text, weighted separately.
func (m *Mem) summaryText() string {
	var b strings.Builder
	for _, s := range m.Summaries {
		for _, v := range []string{s.Request, s.Investigated, s.Learned, s.Completed, s.NextSteps, s.Notes} {
			b.WriteString(v)
			b.WriteByte('\n')
		}
	}
	return b.String()
}

func (m *Mem) obsTitles() string {
	var b strings.Builder
	for _, o := range m.Obs {
		b.WriteString(o.Title + "\n" + o.Subtitle + "\n")
	}
	return b.String()
}

func (m *Mem) obsFacts() string {
	var b strings.Builder
	for _, o := range m.Obs {
		for _, f := range o.Facts {
			b.WriteString(f + "\n")
		}
	}
	return b.String()
}

func defaultMemPath() string {
	if p := os.Getenv("CSESS_MEM_DB"); p != "" {
		return p
	}
	return filepath.Join(home, ".claude-mem", "claude-mem.db")
}

const memChunk = 500 // ids per IN (...) query, below SQLite's variable limit

// LoadMem attaches claude-mem data to the sessions it knows, returning how
// many got some. A missing db returns (0, nil); a db whose schema changed
// returns an error and leaves sessions untouched.
func LoadMem(path string, ss []*Session) (int, error) {
	ms, err := ReadMem(path, ss)
	if err != nil {
		return 0, err
	}
	return attachMem(ss, ms), nil
}

// attachMem sets each session's mem from ms (by session id), returning how
// many have some.
func attachMem(ss []*Session, ms map[string]*Mem) int {
	n := 0
	for _, s := range ss {
		s.mem = ms[s.ID]
		if s.mem != nil {
			n++
		}
	}
	return n
}

// ReadMem reads claude-mem data for ss, keyed by session id, without
// touching ss (safe to run beside the UI). A missing db returns (nil, nil).
func ReadMem(path string, ss []*Session) (map[string]*Mem, error) {
	if _, err := os.Stat(path); err != nil {
		return nil, nil
	}
	db, err := sql.Open("sqlite", "file:"+(&url.URL{Path: path}).EscapedPath()+"?mode=ro&_pragma=busy_timeout(2000)")
	if err != nil {
		return nil, err
	}
	defer db.Close()

	seen := map[string]bool{}
	var ids []string
	for _, s := range ss {
		if !seen[s.ID] {
			seen[s.ID] = true
			ids = append(ids, s.ID)
		}
	}
	mems := map[string]*Mem{} // memory_session_id -> data
	owner := map[string]string{}
	var memIDs []string
	err = inChunks(db, ids, `SELECT content_session_id, memory_session_id FROM sdk_sessions
		WHERE memory_session_id IS NOT NULL AND content_session_id IN (%s)`, func(r *sql.Rows) error {
		var cid, mid string
		if err := r.Scan(&cid, &mid); err != nil {
			return err
		}
		if _, ok := mems[mid]; !ok {
			mems[mid] = &Mem{}
			owner[mid] = cid
			memIDs = append(memIDs, mid)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("claude-mem sessions: %w", err)
	}

	ns := func(v sql.NullString) string { return v.String }
	err = inChunks(db, memIDs, `SELECT memory_session_id, request, investigated, learned, completed, next_steps, notes
		FROM session_summaries WHERE memory_session_id IN (%s) ORDER BY id`, func(r *sql.Rows) error {
		var mid string
		var v [6]sql.NullString
		if err := r.Scan(&mid, &v[0], &v[1], &v[2], &v[3], &v[4], &v[5]); err != nil {
			return err
		}
		m := mems[mid]
		m.Summaries = append(m.Summaries, MemSummary{ns(v[0]), ns(v[1]), ns(v[2]), ns(v[3]), ns(v[4]), ns(v[5])})
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("claude-mem summaries: %w", err)
	}

	err = inChunks(db, memIDs, `SELECT memory_session_id, type, title, subtitle, facts
		FROM observations WHERE memory_session_id IN (%s) ORDER BY id`, func(r *sql.Rows) error {
		var mid, typ string
		var title, sub, facts sql.NullString
		if err := r.Scan(&mid, &typ, &title, &sub, &facts); err != nil {
			return err
		}
		m := mems[mid]
		m.Obs = append(m.Obs, MemObs{Type: typ, Title: ns(title), Subtitle: ns(sub), Facts: parseFacts(ns(facts))})
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("claude-mem observations: %w", err)
	}

	out := map[string]*Mem{}
	for _, mid := range memIDs { // in query order, so merges are stable
		m := mems[mid]
		if len(m.Summaries) == 0 && len(m.Obs) == 0 {
			continue
		}
		cid := owner[mid]
		if have := out[cid]; have == nil {
			out[cid] = m
		} else { // several memory sessions for one transcript: merge
			have.Summaries = append(have.Summaries, m.Summaries...)
			have.Obs = append(have.Obs, m.Obs...)
		}
	}
	return out, nil
}

func defaultMemCachePath() string { return filepath.Join(filepath.Dir(defaultIndexPath()), "mem.gob") }

// loadMemCache reads the claude-mem data saved by the last run, so the list
// shows headlines at once while the db (slow when cold: ~250ms) is re-read.
func loadMemCache(path string) map[string]*Mem {
	var ms map[string]*Mem
	if f, err := os.Open(path); err == nil {
		gob.NewDecoder(f).Decode(&ms) // bad or old file: no cache
		f.Close()
	}
	return ms
}

// saveMemCache merges ms into the cache at path (keeping sessions outside
// this run's -days/-profiles window), writing only if something changed.
func saveMemCache(path string, ms map[string]*Mem) error {
	old := loadMemCache(path)
	if old == nil {
		old = map[string]*Mem{}
	}
	changed := false
	for id, m := range ms {
		if !reflect.DeepEqual(old[id], m) {
			old[id], changed = m, true
		}
	}
	if !changed {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	err = gob.NewEncoder(f).Encode(old)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}

// parseFacts reads claude-mem's facts column: a JSON array of strings, or plain text.
func parseFacts(s string) []string {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	var out []string
	if json.Unmarshal([]byte(s), &out) == nil {
		return out
	}
	return []string{s}
}

// inChunks runs query (with one %s for the placeholders) over ids in chunks.
func inChunks(db *sql.DB, ids []string, query string, row func(*sql.Rows) error) error {
	for len(ids) > 0 {
		n := min(len(ids), memChunk)
		args := make([]any, n)
		for i, id := range ids[:n] {
			args[i] = id
		}
		ph := strings.TrimSuffix(strings.Repeat("?,", n), ",")
		rows, err := db.Query(fmt.Sprintf(query, ph), args...)
		if err != nil {
			return err
		}
		for rows.Next() {
			if err := row(rows); err != nil {
				rows.Close()
				return err
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		ids = ids[n:]
	}
	return nil
}

// freshPrompt is the first prompt of a new session that continues s from its
// claude-mem summary instead of resuming the whole transcript.
func freshPrompt(s *Session) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Continue the work of an earlier Claude Code session %q (id %s, %s).\n", s.Title, s.ID, relTime(s.Updated))
	b.WriteString("Below is claude-mem's summary of it. The full transcript is at " + s.Path + " if you need detail.\n")
	l := s.mem.Latest()
	sec := func(k, v string) {
		if v != "" {
			fmt.Fprintf(&b, "\n## %s\n%s\n", k, v)
		}
	}
	sec("Request", l.Request)
	sec("Completed", l.Completed)
	sec("Learned", l.Learned)
	sec("Next steps", l.NextSteps)
	if len(s.mem.Obs) > 0 {
		b.WriteString("\n## Recent observations\n")
		for _, o := range s.mem.Obs[max(0, len(s.mem.Obs)-15):] {
			fmt.Fprintf(&b, "- [%s] %s\n", o.Type, o.Title)
		}
	}
	b.WriteString("\nRead that, then tell me briefly where things stand and wait for my instructions.")
	return b.String()
}
