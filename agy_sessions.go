package main

import (
	"bufio"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type agyMeta struct {
	Title        string
	CWD          string
	IsSubagent   bool
	LastModified time.Time
}

func isAgyProfile(p Profile) bool {
	if profileKind(p.Name) == "agy" {
		return true
	}
	fi, err := os.Stat(filepath.Join(p.Dir, "brain"))
	return err == nil && fi.IsDir()
}

// loadAgyMeta reads title, workspace CWD, and subagent flags from Antigravity's
// conversation_summaries.db (read-only). Returns an empty map if unavailable.
func loadAgyMeta(dir string) map[string]agyMeta {
	out := map[string]agyMeta{}
	dbPath := filepath.Join(dir, "conversation_summaries.db")
	if _, err := os.Stat(dbPath); err != nil {
		return out
	}
	dsn := "file:" + dbPath + "?mode=ro&_pragma=busy_timeout(1000)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return out
	}
	defer db.Close()

	rows, err := db.Query(`
		SELECT conversation_id, title, workspace_uris, parent_conversation_id, nesting_depth, last_modified_time
		FROM conversation_summaries
	`)
	if err != nil {
		return out
	}
	defer rows.Close()

	for rows.Next() {
		var id, title, urisJSON, parentID, modStr string
		var depth int
		if err := rows.Scan(&id, &title, &urisJSON, &parentID, &depth, &modStr); err != nil {
			continue
		}
		m := agyMeta{
			Title:      strings.TrimSpace(title),
			CWD:        firstWorkspacePath(urisJSON),
			IsSubagent: parentID != "" || depth > 0,
		}
		if t, ok := parseAgyTime(modStr); ok {
			m.LastModified = t
		}
		out[id] = m
	}
	return out
}

func firstWorkspacePath(urisJSON string) string {
	var uris []string
	if json.Unmarshal([]byte(urisJSON), &uris) != nil || len(uris) == 0 {
		return ""
	}
	u := uris[0]
	if strings.HasPrefix(u, "file://") {
		if parsed, err := url.Parse(u); err == nil && parsed.Path != "" {
			return parsed.Path
		}
		return strings.TrimPrefix(u, "file://")
	}
	return u
}

func parseAgyTime(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05.999999999-07:00",
		"2006-01-02 15:04:05.999999999+00:00",
		"2006-01-02 15:04:05-07:00",
		"2006-01-02 15:04:05",
	} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

func extractUserRequest(content string) string {
	const openTag = "<USER_REQUEST>"
	const closeTag = "</USER_REQUEST>"
	if i := strings.Index(content, openTag); i >= 0 {
		rest := content[i+len(openTag):]
		if j := strings.Index(rest, closeTag); j >= 0 {
			return strings.TrimSpace(rest[:j])
		}
		return strings.TrimSpace(rest)
	}
	return strings.TrimSpace(content)
}

type agyLine struct {
	Type      string `json:"type"`
	Source    string `json:"source"`
	CreatedAt string `json:"created_at"`
	Content   string `json:"content"`
	ToolCalls []struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	} `json:"tool_calls"`
}

// parseAgySession parses an Antigravity transcript.jsonl into a csess Session.
func parseAgySession(r io.Reader) (*Session, error) {
	br := bufio.NewReaderSize(r, 64*1024)
	s := &Session{}
	firstSeen := false
	for {
		line, err := br.ReadBytes('\n')
		if len(line) > 0 {
			var l agyLine
			if json.Unmarshal(line, &l) == nil {
				if !firstSeen {
					firstSeen = true
					// Subagent conversations start with SYSTEM_MESSAGE rather than USER_EXPLICIT.
					if l.Type == "SYSTEM_MESSAGE" {
						return s, nil
					}
				}
				if t, ok := parseAgyTime(l.CreatedAt); ok {
					if s.Started.IsZero() {
						s.Started = t
					}
					if t.After(s.Updated) {
						s.Updated = t
					}
				}
				switch l.Type {
				case "USER_INPUT":
					if l.Source != "USER_EXPLICIT" && l.Source != "" {
						break
					}
					if p := extractUserRequest(l.Content); p != "" {
						s.Prompts = append(s.Prompts, p)
						s.Replies = append(s.Replies, "")
						s.Tools = append(s.Tools, "")
					}
				case "PLANNER_RESPONSE":
					n := len(s.Prompts) - 1
					if t := strings.TrimSpace(l.Content); t != "" {
						s.LastReply = t
						if n >= 0 && len(s.Replies[n]) < maxReply {
							rep := s.Replies[n]
							if rep != "" {
								rep += "\n"
							}
							s.Replies[n] = clip(rep+t, maxReply)
						}
					}
					if n >= 0 && len(l.ToolCalls) > 0 {
						var ts []string
						for _, tc := range l.ToolCalls {
							var args struct {
								Path        string `json:"Path"`
								CommandLine string `json:"CommandLine"`
								Query       string `json:"query"`
							}
							_ = json.Unmarshal(tc.Arguments, &args)
							for _, v := range []string{args.Path, args.CommandLine, args.Query} {
								if v = oneLine(v); v != "" {
									ts = append(ts, clip(shortPath(v), maxToolArg))
								}
							}
						}
						if len(ts) > 0 {
							cur := s.Tools[n]
							if cur != "" {
								cur += "\n"
							}
							s.Tools[n] = cur + strings.Join(ts, "\n")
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
	if len(s.Prompts) > 0 {
		s.Title = firstLine(s.Prompts[0], 80)
	}
	return s, nil
}
