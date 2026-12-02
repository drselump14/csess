package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestTmuxSessionName(t *testing.T) {
	at := time.Date(2026, 12, 2, 7, 45, 12, 0, time.Local)
	if got := tmuxSessionName(&Session{Profile: "work", CWD: "/r/my.proj"}, at); got != "work-my_proj-074512" {
		t.Errorf("got %s", got)
	}
	if got := tmuxSessionName(&Session{Profile: "personal"}, at); got != "personal-claude-074512" {
		t.Errorf("no cwd: got %s", got)
	}
}

func TestTmuxNewArgs(t *testing.T) {
	s := &Session{ID: "abc", CWD: "/proj", Profile: "work"}
	argv := []string{"claude", "--resume", "abc"}
	env := []string{"PATH=/opt/homebrew/bin", "CLAUDE_CONFIG_DIR=/h/.claude-work"}

	got := strings.Join(tmuxNewArgs("w-1", s, "/bin/claude", argv, env), " ")
	want := `tmux -L w-1 new-session -s w-1 -c /proj env -u CLAUDE_CONFIG_DIR PATH=/opt/homebrew/bin CLAUDE_CONFIG_DIR=/h/.claude-work /bin/claude --resume abc` +
		` ; set-option -t =w-1: @claude 1 ; set-option -t =w-1: status off ; bind-key -n C-\ detach-client`
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	got = strings.Join(tmuxNewArgs("w-1", &Session{ID: "abc"}, "/bin/claude", argv, nil), " ")
	if !strings.HasPrefix(got, "tmux -L w-1 new-session -s w-1 env -u CLAUDE_CONFIG_DIR /bin/claude --resume abc ;") {
		t.Errorf("no cwd, default profile: %s", got)
	}
}

func TestRunningSession(t *testing.T) {
	old := sessionStateDir
	sessionStateDir = t.TempDir()
	defer func() { sessionStateDir = old }()

	write := func(id string, pid int) {
		js := `{"pid":` + strconv.Itoa(pid) + `,"tmux":"/tmp/tmux-1/default,1,0","tmux_pane":"%3"}`
		if err := os.WriteFile(filepath.Join(sessionStateDir, id+".json"), []byte(js), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("live", os.Getpid())
	write("dead", 0x7ffffff0)
	st := runningSession("live")
	if st == nil || st.TmuxPane != "%3" || !strings.HasPrefix(st.Tmux, "/tmp/tmux-1/default") {
		t.Errorf("live: %+v", st)
	}
	if runningSession("dead") != nil {
		t.Error("dead pid reported running")
	}
	if runningSession("missing") != nil {
		t.Error("missing state reported running")
	}
}
