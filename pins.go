package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Pins are sessions the user wants at hand: listed first, shown even when
// older than -days. Kept by session id in a small JSON file.
type Pins map[string]time.Time // session id → when pinned

func defaultPinsPath() string {
	if p := os.Getenv("CSESS_PINS"); p != "" {
		return p
	}
	base := os.Getenv("XDG_STATE_HOME")
	if base == "" {
		base = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(base, "csess", "pins.json")
}

// LoadPins reads path; a missing or unreadable file is no pins.
func LoadPins(path string) Pins {
	p := Pins{}
	if b, err := os.ReadFile(path); err == nil {
		json.Unmarshal(b, &p)
	}
	return p
}

// Save writes the pins atomically.
func (p Pins) Save(path string) error {
	b, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// findSession returns the transcript of session id across the known
// profiles (and extra profile dirs).
func findSession(id string, extra []Profile) (string, error) {
	if id == "" || strings.ContainsAny(id, `/\*?[`) {
		return "", fmt.Errorf("bad session id %q", id)
	}
	seen := map[string]bool{}
	var dirs []string
	for _, d := range knownProfiles {
		dirs = append(dirs, d)
	}
	for _, p := range extra {
		dirs = append(dirs, p.Dir)
	}
	sort.Strings(dirs)
	for _, d := range dirs {
		if seen[d] {
			continue
		}
		seen[d] = true
		if m, _ := filepath.Glob(filepath.Join(d, "projects", "*", id+".jsonl")); len(m) > 0 {
			return m[0], nil
		}
	}
	return "", fmt.Errorf("no session %s in %s", id, strings.Join(dirs, ", "))
}

// renameSession sets the session's title the way Claude Code's /rename
// does (a custom-title line), so claude's own /resume picker shows it too.
// The file's mtime is kept, so renaming doesn't make a session look active.
func renameSession(path, id, title string) error {
	title = oneLine(title)
	if title == "" {
		return errors.New("empty title")
	}
	fi, err := os.Stat(path)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_APPEND, 0)
	if err != nil {
		return err
	}
	line, _ := json.Marshal(map[string]string{"type": "custom-title", "customTitle": title, "sessionId": id})
	if fi.Size() > 0 { // make sure we start on a fresh line
		last := make([]byte, 1)
		if _, err := f.ReadAt(last, fi.Size()-1); err == nil && last[0] != '\n' {
			line = append([]byte{'\n'}, line...)
		}
	}
	_, err = f.Write(append(line, '\n'))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Chtimes(path, time.Now(), fi.ModTime())
}

// runSubcommand handles `csess pin|unpin|rename|pins ...`; ok is false when
// args aren't a subcommand (then the TUI runs).
func runSubcommand(args []string, stdout io.Writer) (ok bool, err error) {
	if len(args) == 0 {
		return false, nil
	}
	pinsPath := defaultPinsPath()
	switch args[0] {
	case "pin":
		fs := flag.NewFlagSet("pin", flag.ContinueOnError)
		title := fs.String("title", "", "also rename the session")
		if err := fs.Parse(args[1:]); err != nil {
			return true, err
		}
		id, err := oneID(fs.Args())
		if err != nil {
			return true, err
		}
		path, err := findSession(id, nil)
		if err != nil {
			return true, err
		}
		if *title != "" {
			if err := renameSession(path, id, *title); err != nil {
				return true, err
			}
		}
		p := LoadPins(pinsPath)
		if _, had := p[id]; !had {
			p[id] = time.Now()
		}
		if err := p.Save(pinsPath); err != nil {
			return true, err
		}
		fmt.Fprintf(stdout, "pinned %s%s\n", id, titleSuffix(*title))
	case "unpin":
		id, err := oneID(args[1:])
		if err != nil {
			return true, err
		}
		p := LoadPins(pinsPath)
		if _, had := p[id]; !had {
			fmt.Fprintf(stdout, "%s was not pinned\n", id)
			return true, nil
		}
		delete(p, id)
		if err := p.Save(pinsPath); err != nil {
			return true, err
		}
		fmt.Fprintf(stdout, "unpinned %s\n", id)
	case "rename":
		if len(args) < 3 {
			return true, errors.New("usage: csess rename SESSION_ID TITLE...")
		}
		path, err := findSession(args[1], nil)
		if err != nil {
			return true, err
		}
		title := strings.Join(args[2:], " ")
		if err := renameSession(path, args[1], title); err != nil {
			return true, err
		}
		fmt.Fprintf(stdout, "renamed %s%s\n", args[1], titleSuffix(title))
	case "pins":
		p := LoadPins(pinsPath)
		ids := make([]string, 0, len(p))
		for id := range p {
			ids = append(ids, id)
		}
		sort.Slice(ids, func(a, b int) bool { return p[ids[a]].After(p[ids[b]]) })
		for _, id := range ids {
			title := ""
			if path, err := findSession(id, nil); err == nil {
				if f, err := os.Open(path); err == nil {
					if s, err := parseSession(f); err == nil {
						title = s.Title
					}
					f.Close()
				}
			}
			fmt.Fprintf(stdout, "%s  %s  %s\n", p[id].Local().Format("2006-01-02"), id, title)
		}
	default:
		return false, nil
	}
	return true, nil
}

func oneID(args []string) (string, error) {
	if len(args) != 1 {
		return "", errors.New("give exactly one SESSION_ID (inside Claude Code skills: ${CLAUDE_SESSION_ID})")
	}
	return args[0], nil
}

func titleSuffix(t string) string {
	if t == "" {
		return ""
	}
	return fmt.Sprintf(" as %q", oneLine(t))
}

// pinnedFirst moves pinned sessions to the front, keeping the rest in
// order. byPinTime sorts the pinned ones newest pin first; otherwise they
// keep their order in ss (search relevance).
func pinnedFirst(ss []*Session, p Pins, byPinTime bool) []*Session {
	rows := make([]Row, len(ss))
	for i, s := range ss {
		rows[i] = Row{s, -1}
	}
	rows = pinnedRowsFirst(rows, p, byPinTime)
	out := make([]*Session, len(rows))
	for i, r := range rows {
		out[i] = r.S
	}
	return out
}

// pinnedRowsFirst is pinnedFirst for result rows.
func pinnedRowsFirst(rs []Row, p Pins, byPinTime bool) []Row {
	if len(p) == 0 {
		return rs
	}
	var pinned, rest []Row
	for _, r := range rs {
		if _, ok := p[r.S.ID]; ok {
			pinned = append(pinned, r)
		} else {
			rest = append(rest, r)
		}
	}
	if byPinTime {
		sort.SliceStable(pinned, func(a, b int) bool { return p[pinned[a].S.ID].After(p[pinned[b].S.ID]) })
	}
	return append(pinned, rest...)
}
