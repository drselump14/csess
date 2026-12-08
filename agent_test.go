package main

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestLastAgentPersistence(t *testing.T) {
	p := filepath.Join(t.TempDir(), "last-agent")
	if got := loadLastAgent(p); got != 0 {
		t.Fatalf("default = %d, want 0", got)
	}
	saveLastAgent(p, "agy")
	if got := loadLastAgent(p); got != 2 {
		t.Fatalf("after save agy = %d, want 2", got)
	}
	saveLastAgent(p, "cpr")
	if got := loadLastAgent(p); got != 1 {
		t.Fatalf("after save cpr = %d, want 1", got)
	}
}

func TestSessionCmdForAgent(t *testing.T) {
	s := &Session{ID: "abc", ProfileDir: knownProfiles["work"], CWD: "/tmp"}
	_, argv, env := sessionCmdForAgent(s, false, "cwk")
	if len(argv) != 3 || argv[1] != "--resume" || argv[2] != "abc" {
		t.Fatalf("cwk same profile argv = %v", argv)
	}
	if configDir(env) != knownProfiles["work"] {
		t.Fatalf("cwk env CLAUDE_CONFIG_DIR = %q", configDir(env))
	}

	_, argv, env = sessionCmdForAgent(s, false, "cpr")
	if len(argv) != 1 || argv[0] != "claude" {
		t.Fatalf("cpr different profile argv = %v", argv)
	}
	if configDir(env) != knownProfiles["personal"] {
		t.Fatalf("cpr env CLAUDE_CONFIG_DIR = %q", configDir(env))
	}

	_, argv, _ = sessionCmdForAgent(s, false, "agy")
	if len(argv) != 1 || argv[0] != "agy" {
		t.Fatalf("agy argv = %v", argv)
	}
}

func TestAgyToClaudeHandoff(t *testing.T) {
	s := &Session{
		ID:        "30a8a457",
		Profile:   "agy",
		Title:     "Setup Gemini API",
		Path:      "/tmp/transcript.jsonl",
		Prompts:   []string{"enable keychain", "add normal mode"},
		LastReply: "Stored key in keychain and added j/k normal mode.",
	}
	_, argv, env := sessionCmdForAgent(s, false, "cwk")
	if len(argv) != 2 || argv[0] != "claude" {
		t.Fatalf("expected claude handoff argv, got %v", argv)
	}
	if configDir(env) != knownProfiles["work"] {
		t.Fatalf("expected work profile dir, got %q", configDir(env))
	}
	if !strings.Contains(argv[1], "Antigravity") || !strings.Contains(argv[1], "add normal mode") {
		t.Fatalf("handoff prompt missing context: %q", argv[1])
	}
}

func TestSessionAgent(t *testing.T) {
	for prof, want := range map[string]int{"work": 0, "personal": 1, "agy": 2, "default": -1, "": -1} {
		if got := sessionAgent(&Session{Profile: prof}); got != want {
			t.Errorf("sessionAgent(%q) = %d, want %d", prof, got, want)
		}
	}
	if got := sessionAgent(nil); got != -1 {
		t.Errorf("sessionAgent(nil) = %d, want -1", got)
	}
}
