package main

import (
	"strings"
	"testing"
)

func TestParseAgySession(t *testing.T) {
	raw := strings.Join([]string{
		`{"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2026-12-08T11:00:00Z","content":"<USER_REQUEST>\nfix the search lag\n</USER_REQUEST>\n<ADDITIONAL_METADATA>\nfoo\n</ADDITIONAL_METADATA>"}`,
		`{"type":"PLANNER_RESPONSE","source":"MODEL","created_at":"2026-12-08T11:00:05Z","content":"Made it async and debounced.","tool_calls":[{"name":"run_command","arguments":{"CommandLine":"go test ./..."}}]}`,
	}, "\n")

	s, err := parseAgySession(strings.NewReader(raw))
	if err != nil {
		t.Fatalf("parseAgySession: %v", err)
	}
	if len(s.Prompts) != 1 || s.Prompts[0] != "fix the search lag" {
		t.Fatalf("prompts = %v", s.Prompts)
	}
	if len(s.Replies) != 1 || s.Replies[0] != "Made it async and debounced." {
		t.Fatalf("replies = %v", s.Replies)
	}
	if s.Title != "fix the search lag" {
		t.Fatalf("title = %q", s.Title)
	}
	if !strings.Contains(s.Tools[0], "go test ./...") {
		t.Fatalf("tools = %q", s.Tools[0])
	}
}

func TestParseAgySubagentSkipped(t *testing.T) {
	raw := `{"type":"SYSTEM_MESSAGE","source":"SYSTEM","created_at":"2026-12-08T11:00:00Z","content":"subagent"}`
	s, err := parseAgySession(strings.NewReader(raw))
	if err != nil {
		t.Fatalf("parseAgySession: %v", err)
	}
	if len(s.Prompts) != 0 {
		t.Fatalf("expected 0 prompts for subagent, got %d", len(s.Prompts))
	}
}

func TestAgyResumeCommand(t *testing.T) {
	s := &Session{ID: "30a8a457-416f-4508-823e-5f8623d8a987", Profile: "agy", CWD: "/tmp"}
	_, argv, _ := sessionCmdForAgent(s, false, "agy")
	if len(argv) != 3 || argv[0] != "agy" || argv[1] != "-r" || argv[2] != s.ID {
		t.Fatalf("agy resume argv = %v", argv)
	}
}
