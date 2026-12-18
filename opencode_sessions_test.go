package main

import (
	"database/sql"
	"path/filepath"
	"testing"
)

func TestLoadOpencodeSessions(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "opencode.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, q := range []string{
		`CREATE TABLE session_v2 (id TEXT PRIMARY KEY, parent_id TEXT, project_id TEXT NOT NULL, slug TEXT NOT NULL,
			directory TEXT, title TEXT, version TEXT NOT NULL, time_created INTEGER NOT NULL, time_updated INTEGER NOT NULL,
			time_archived INTEGER)`,
		`CREATE TABLE session_message (id TEXT PRIMARY KEY, session_id TEXT NOT NULL, type TEXT NOT NULL, seq INTEGER NOT NULL,
			time_created INTEGER NOT NULL, time_updated INTEGER NOT NULL, data TEXT NOT NULL)`,
		`CREATE TABLE session_part (message_id TEXT NOT NULL, session_id TEXT NOT NULL, ordinal INTEGER NOT NULL,
			type TEXT NOT NULL, call_id TEXT, time_created INTEGER NOT NULL, time_updated INTEGER NOT NULL, data TEXT NOT NULL)`,
		`INSERT INTO session_v2 (id, parent_id, project_id, slug, directory, title, version, time_created, time_updated)
			VALUES ('ses_a', NULL, 'p', 'slug', '/tmp/proj', 'Fix the parser', '2', 1000, 2000)`,
		`INSERT INTO session_message (id, session_id, type, seq, time_created, time_updated, data)
			VALUES ('m1', 'ses_a', 'user', 1, 1000, 1000, '{"text":"fix the parser"}')`,
		`INSERT INTO session_message (id, session_id, type, seq, time_created, time_updated, data)
			VALUES ('m2', 'ses_a', 'assistant', 2, 1500, 1500, '{}')`,
		`INSERT INTO session_part (message_id, session_id, ordinal, type, time_created, time_updated, data)
			VALUES ('m2', 'ses_a', 0, 'text', 1500, 1500, '{"type":"text","text":"Done, parser fixed."}')`,
		`INSERT INTO session_part (message_id, session_id, ordinal, type, time_created, time_updated, data)
			VALUES ('m2', 'ses_a', 1, 'tool', 1500, 1500, '{"type":"tool","name":"edit","state":{"input":{"filePath":"/tmp/proj/parser.go"}}}')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}

	ss := loadOpencodeSessions(Profile{Name: "opencode", Dir: filepath.Dir(dbPath)}, ScanOptions{})
	if len(ss) != 1 {
		t.Fatalf("got %d sessions, want 1", len(ss))
	}
	s := ss[0]
	if s.Profile != "opencode" || s.CWD != "/tmp/proj" || s.Title != "Fix the parser" {
		t.Errorf("session = %+v", s)
	}
	if len(s.Prompts) != 1 || s.Prompts[0] != "fix the parser" {
		t.Errorf("prompts = %v", s.Prompts)
	}
	if s.LastReply != "Done, parser fixed." {
		t.Errorf("last reply = %q", s.LastReply)
	}
	if len(s.Tools) != 1 || s.Tools[0] != "/tmp/proj/parser.go" {
		t.Errorf("tools = %v", s.Tools)
	}
	if s.Updated.UnixMilli() != 2000 {
		t.Errorf("updated = %v", s.Updated)
	}
}

func TestOpencodeResumeCmd(t *testing.T) {
	// Use the built-in registry: the local agents.json may exclude opencode.
	saved := agents
	agents = builtinAgents()
	defer func() { agents = saved }()
	s := &Session{ID: "ses_x", Profile: "opencode"}
	_, argv, _ := resumeCmd(s)
	if len(argv) != 3 || argv[0] != "opencode" || argv[1] != "--session" || argv[2] != "ses_x" {
		t.Errorf("resume argv = %v", argv)
	}
	_, argv, _ = sessionCmdForAgent(s, false, "opencode")
	if len(argv) != 3 || argv[1] != "--session" {
		t.Errorf("agent argv = %v", argv)
	}
}
