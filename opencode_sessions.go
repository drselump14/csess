package main

import (
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// opencode stores every session in one sqlite db instead of jsonl files:
// ~/.local/share/opencode/opencode.db (session_v2 + session_message/session_part).

func isOpencodeProfile(p Profile) bool { return profileKind(p.Name) == "opencode" }

func opencodeDBPath(p Profile) string {
	dir := p.Dir
	if dir == "" {
		dir = filepath.Join(home, ".local", "share", "opencode")
	}
	return filepath.Join(dir, "opencode.db")
}

func opencodeTime(ms int64) time.Time {
	if ms <= 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms)
}

// jsonField returns a top-level string field of a JSON object.
func jsonField(raw, key string) string {
	var m map[string]any
	if json.Unmarshal([]byte(raw), &m) != nil {
		return ""
	}
	s, _ := m[key].(string)
	return s
}

// opencodeToolTarget is what a tool part touched: the command, path, pattern, or URL.
func opencodeToolTarget(raw string) string {
	var part struct {
		Name  string `json:"name"`
		State struct {
			Input struct {
				Command  string `json:"command"`
				FilePath string `json:"filePath"`
				Path     string `json:"path"`
				Pattern  string `json:"pattern"`
				URL      string `json:"url"`
			} `json:"input"`
		} `json:"state"`
	}
	if json.Unmarshal([]byte(raw), &part) != nil {
		return ""
	}
	in := part.State.Input
	for _, v := range []string{in.FilePath, in.Path, in.Command, in.URL} {
		if v = oneLine(v); v != "" {
			return clip(shortPath(v), maxToolArg)
		}
	}
	if in.Pattern != "" {
		p := in.Pattern
		if in.Path != "" {
			p += " in " + shortPath(in.Path)
		}
		return clip(oneLine(p), maxToolArg)
	}
	return ""
}

// loadOpencodeMessages fills Prompts/Replies/Tools from the session's messages.
func loadOpencodeMessages(db *sql.DB, s *Session) {
	rows, err := db.Query(`
		SELECT m.type, p.type, m.data, p.data
		FROM session_message m
		LEFT JOIN session_part p ON p.message_id = m.id
		WHERE m.session_id = ?
		ORDER BY m.seq, p.ordinal`, s.ID)
	if err != nil {
		return
	}
	defer rows.Close()
	for rows.Next() {
		var msgType string
		var partType, partData sql.NullString
		var msgData string
		if err := rows.Scan(&msgType, &partType, &msgData, &partData); err != nil {
			continue
		}
		switch {
		case msgType == "user" && !partType.Valid:
			if p := cleanPrompt(jsonField(msgData, "text")); p != "" {
				s.Prompts = append(s.Prompts, p)
				s.Replies = append(s.Replies, "")
				s.Tools = append(s.Tools, "")
			}
		case msgType == "assistant" && partType.String == "text":
			n := len(s.Prompts) - 1
			if n < 0 {
				continue
			}
			if t := strings.TrimSpace(jsonField(partData.String, "text")); t != "" {
				s.LastReply = t
				if len(s.Replies[n]) < maxReply {
					if s.Replies[n] != "" {
						s.Replies[n] += "\n"
					}
					s.Replies[n] = clip(s.Replies[n]+t, maxReply)
				}
			}
		case partType.String == "tool":
			n := len(s.Prompts) - 1
			if n < 0 {
				continue
			}
			if t := opencodeToolTarget(partData.String); t != "" {
				if s.Tools[n] != "" {
					s.Tools[n] += "\n"
				}
				s.Tools[n] += t
			}
		}
	}
}

// loadOpencodeSessions reads top-level opencode sessions from its sqlite db.
func loadOpencodeSessions(p Profile, opt ScanOptions) []*Session {
	dbPath := opencodeDBPath(p)
	if _, err := os.Stat(dbPath); err != nil {
		return nil
	}
	db, err := sql.Open("sqlite", "file:"+dbPath+"?mode=ro&_pragma=busy_timeout(1000)")
	if err != nil {
		return nil
	}
	defer db.Close()

	rows, err := db.Query(`
		SELECT id, COALESCE(title, ''), COALESCE(directory, ''),
		       time_created, time_updated, COALESCE(time_archived, 0)
		FROM session_v2
		WHERE parent_id IS NULL
		ORDER BY time_updated DESC`)
	if err != nil {
		return nil
	}
	var out []*Session
	for rows.Next() {
		var id, title, dir string
		var created, updated, archived int64
		if err := rows.Scan(&id, &title, &dir, &created, &updated, &archived); err != nil {
			continue
		}
		if archived != 0 {
			continue
		}
		_, keep := opt.Keep[id]
		if !opt.Since.IsZero() && opencodeTime(updated).Before(opt.Since) && !keep {
			continue
		}
		s := &Session{
			ID:         id,
			Profile:    p.Name,
			ProfileDir: p.Dir,
			Path:       dbPath + "#" + id,
			Title:      strings.TrimSpace(title),
			CWD:        dir,
			LastCWD:    dir,
			Started:    opencodeTime(created),
			Updated:    opencodeTime(updated),
		}
		loadOpencodeMessages(db, s)
		if len(s.Prompts) == 0 {
			continue
		}
		if s.Title == "" {
			s.Title = firstLine(s.Prompts[0], 80)
		}
		out = append(out, s)
	}
	return out
}
