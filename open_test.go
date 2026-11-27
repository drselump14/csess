package main

import (
	"os/exec"
	"strings"
	"testing"
)

func TestShellLine(t *testing.T) {
	s := &Session{ID: "abc", CWD: "/tmp/it's here"}
	got := shellLine(s, "/bin/claude", []string{"claude", "--resume", "abc"}, []string{"CLAUDE_CONFIG_DIR=/h/.claude-work"})
	want := `cd '/tmp/it'\''s here' && CLAUDE_CONFIG_DIR='/h/.claude-work' '/bin/claude' '--resume' 'abc'`
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	got = shellLine(&Session{ID: "abc"}, "/bin/claude", []string{"claude", "--resume", "abc"}, nil)
	if want := `env -u CLAUDE_CONFIG_DIR '/bin/claude' '--resume' 'abc'`; got != want {
		t.Errorf("default profile: got %s", got)
	}
}

func TestShellLineRunsInSh(t *testing.T) {
	s := &Session{ID: "x y", CWD: "/"}
	line := shellLine(s, "echo", []string{"claude", "--resume", s.ID}, []string{"CLAUDE_CONFIG_DIR=/a b"})
	out, err := exec.Command("sh", "-c", line+` && echo "$PWD"`).Output()
	if err != nil {
		t.Fatal(err)
	}
	if got := string(out); got != "--resume x y\n/\n" {
		t.Errorf("sh output %q", got)
	}
}

func TestKittyArgs(t *testing.T) {
	s := &Session{ID: "abc", CWD: "/proj", Profile: "work"}
	argv := []string{"claude", "--resume", "abc"}
	work := []string{"CLAUDE_CONFIG_DIR=/h/.claude-work"}

	got := strings.Join(kittyArgs(openKittyWindow, "unix:/tmp/k-1", s, "/bin/claude", argv, work), " ")
	want := "kitty @ --to unix:/tmp/k-1 launch --type=os-window --title=claude work --cwd=/proj --env=CLAUDE_CONFIG_DIR=/h/.claude-work /bin/claude --resume abc"
	if got != want {
		t.Errorf("remote window:\ngot  %s\nwant %s", got, want)
	}

	got = strings.Join(kittyArgs(openKittyTab, "unix:/tmp/k-1", s, "/bin/claude", argv, nil), " ")
	if !strings.Contains(got, "--type=tab") || !strings.Contains(got, "--env=CLAUDE_CONFIG_DIR /bin/claude") {
		t.Errorf("remote tab, default profile: %s", got)
	}

	got = strings.Join(kittyArgs(openKittyWindow, "", s, "/bin/claude", argv, work), " ")
	want = "kitty --single-instance --title=claude work --directory=/proj env -u CLAUDE_CONFIG_DIR CLAUDE_CONFIG_DIR=/h/.claude-work /bin/claude --resume abc"
	if got != want {
		t.Errorf("no remote:\ngot  %s\nwant %s", got, want)
	}
}
