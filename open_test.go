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

	join := func(a []string, _ bool) string { return strings.Join(a, " ") }
	fresh := "kitty --single-instance --instance-group=csess --directory=/proj env -u CLAUDE_CONFIG_DIR CLAUDE_CONFIG_DIR=/h/.claude-work /bin/claude --resume abc"

	// kitty-window is always a fresh kitty process, even with a socket.
	for _, listen := range []string{"unix:/tmp/k-1", ""} {
		args, remote := kittyArgs(openKittyWindow, listen, s, "/bin/claude", argv, work)
		if got := strings.Join(args, " "); got != fresh || remote {
			t.Errorf("window (listen=%q, remote=%v):\ngot  %s\nwant %s", listen, remote, got, fresh)
		}
	}

	got := join(kittyArgs(openKittyTab, "unix:/tmp/k-1", s, "/bin/claude", argv, work))
	want := "kitty @ --to unix:/tmp/k-1 launch --type=tab --cwd=/proj --env=CLAUDE_CONFIG_DIR=/h/.claude-work /bin/claude --resume abc"
	if got != want {
		t.Errorf("remote tab:\ngot  %s\nwant %s", got, want)
	}
	got = join(kittyArgs(openKittyTab, "unix:/tmp/k-1", s, "/bin/claude", argv, nil))
	if !strings.Contains(got, "--env=CLAUDE_CONFIG_DIR /bin/claude") {
		t.Errorf("remote tab, default profile: %s", got)
	}
	if got := join(kittyArgs(openKittyTab, "", s, "/bin/claude", argv, work)); got != fresh {
		t.Errorf("tab without socket should be fresh window: %s", got)
	}

	// PATH is forwarded so the statusLine command finds node/jq.
	withPath := append([]string{"PATH=/opt/homebrew/bin:/usr/bin"}, work...)
	got = join(kittyArgs(openKittyTab, "unix:/tmp/k-1", s, "/bin/claude", argv, withPath))
	if !strings.Contains(got, "--env=PATH=/opt/homebrew/bin:/usr/bin ") {
		t.Errorf("remote PATH not forwarded: %s", got)
	}
	got = join(kittyArgs(openKittyWindow, "", s, "/bin/claude", argv, withPath))
	if !strings.Contains(got, "env -u CLAUDE_CONFIG_DIR PATH=/opt/homebrew/bin:/usr/bin ") {
		t.Errorf("fresh PATH not forwarded: %s", got)
	}
}
