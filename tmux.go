package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// Sessions are resumed inside a dedicated tmux session (like the cwk/cpr shell
// functions) so they survive the terminal quitting. The tmux session runs
// claude as its only command, so it ends when claude exits, and it is tagged
// with the @claude session option so `ccs kill` / claude-top kill the whole
// tmux session along with claude.

// liveState is the part of ~/.claude/session-state/<id>.json (written by the
// claude-top session-state hook) needed to find a running session.
type liveState struct {
	PID      int    `json:"pid"`
	Tmux     string `json:"tmux"`
	TmuxPane string `json:"tmux_pane"`
}

var sessionStateDir = filepath.Join(home, ".claude", "session-state")

func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// runningSession returns the live state of session id if its claude process is
// still running, else nil.
func runningSession(id string) *liveState {
	b, err := os.ReadFile(filepath.Join(sessionStateDir, id+".json"))
	if err != nil {
		return nil
	}
	var st liveState
	if json.Unmarshal(b, &st) != nil || !pidAlive(st.PID) {
		return nil
	}
	return &st
}

func tmuxBin() string {
	if p, err := exec.LookPath("tmux"); err == nil {
		return p
	}
	for _, p := range []string{"/opt/homebrew/bin/tmux", "/usr/local/bin/tmux"} {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return ""
}

// tmuxSessionName is "<profile>-<cwd basename>-HHMMSS", matching cwk/cpr.
// tmux forbids '.' and ':' in session names.
func tmuxSessionName(s *Session, now time.Time) string {
	dir := filepath.Base(s.CWD)
	if s.CWD == "" || dir == "/" || dir == "." {
		dir = "claude"
	}
	name := fmt.Sprintf("%s-%s-%s", s.Profile, dir, now.Format("150405"))
	return strings.NewReplacer(".", "_", ":", "_").Replace(name)
}

// innerCmd is the claude command line with its profile and PATH pinned via
// env, since the tmux server's environment may belong to another profile.
func innerCmd(bin string, argv, env []string) []string {
	cmd := []string{"env", "-u", "CLAUDE_CONFIG_DIR"}
	if p := envValue(env, "PATH"); p != "" {
		cmd = append(cmd, "PATH="+p)
	}
	if cfg := configDir(env); cfg != "" {
		cmd = append(cmd, "CLAUDE_CONFIG_DIR="+cfg)
	}
	return append(append(cmd, bin), argv[1:]...)
}

// tmuxNewArgs builds `tmux new-session ...` for s (argv[0] is "tmux").
// Inside tmux (nested) the session is created detached and the current client
// switches to it; otherwise the tmux client attaches in this terminal.
func tmuxNewArgs(name string, nested bool, s *Session, bin string, argv, env []string) []string {
	args := []string{"tmux", "new-session"}
	if nested {
		args = append(args, "-d")
	}
	args = append(args, "-s", name)
	if s.CWD != "" {
		args = append(args, "-c", s.CWD)
	}
	args = append(args, innerCmd(bin, argv, env)...)
	args = append(args, ";", "set-option", "-t", "="+name+":", "@claude", "1")
	if nested {
		args = append(args, ";", "switch-client", "-t", "="+name)
	}
	return args
}

func tmuxOut(args ...string) (string, error) {
	out, err := exec.Command(args[0], args[1:]...).Output()
	return strings.TrimSpace(string(out)), err
}

// focusRunning brings an already-running session to the front instead of
// starting a second claude on the same transcript.
func focusRunning(st *liveState, mode string, s *Session) error {
	if tb := tmuxBin(); tb != "" && st.Tmux != "" && st.TmuxPane != "" {
		sock := strings.Split(st.Tmux, ",")[0]
		t := []string{tb, "-S", sock}
		if sess, err := tmuxOut(append(t, "display", "-p", "-t", st.TmuxPane, "#{session_name}")...); err == nil && sess != "" {
			tmuxOut(append(t, "select-window", "-t", st.TmuxPane)...)
			tmuxOut(append(t, "select-pane", "-t", st.TmuxPane)...)
			cur := os.Getenv("TMUX")
			if cur != "" && strings.Split(cur, ",")[0] == sock {
				fmt.Fprintf(os.Stderr, "csess: session already running, switching to tmux session %s\n", sess)
				_, err := tmuxOut(append(t, "switch-client", "-t", "="+sess)...)
				return err
			}
			clients, _ := tmuxOut(append(t, "list-clients", "-t", "="+sess, "-F", "#{client_pid}")...)
			if cur == "" && clients == "" && (mode == "" || mode == openHere) {
				fmt.Fprintf(os.Stderr, "csess: session already running, attaching tmux session %s\n", sess)
				return syscall.Exec(tb, append(t, "attach-session", "-t", "="+sess), os.Environ())
			}
		}
	}
	// attached elsewhere or not in tmux: ccs knows how to focus the kitty pane
	ccs, err := exec.LookPath("ccs")
	if err != nil {
		return fmt.Errorf("session %s already running (pid %d); install ccs to focus it", s.ID, st.PID)
	}
	fmt.Fprintf(os.Stderr, "csess: session already running, focusing it\n")
	cmd := exec.Command(ccs, "focus", s.ID)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	return cmd.Run()
}

// envWithout returns os.Environ() minus the given keys.
func envWithout(keys ...string) []string {
	var out []string
outer:
	for _, e := range os.Environ() {
		for _, k := range keys {
			if strings.HasPrefix(e, k+"=") {
				continue outer
			}
		}
		out = append(out, e)
	}
	return out
}
