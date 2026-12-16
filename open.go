package main

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

// Open modes for -open. Anything else is a shell command (see openCustom).
const (
	openHere        = "here"
	openKittyWindow = "kitty-window"
	openKittyTab    = "kitty-tab"
)

// envValue returns the last value of key in env, or "".
func envValue(env []string, key string) string {
	v := ""
	for _, e := range env {
		if x, ok := strings.CutPrefix(e, key+"="); ok {
			v = x
		}
	}
	return v
}

// configDir returns the CLAUDE_CONFIG_DIR value resumeCmd set, or "" for the default profile.
func configDir(env []string) string { return envValue(env, "CLAUDE_CONFIG_DIR") }

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// shellLine is the resume command as one sh line (what -print outputs).
func shellLine(s *Session, bin string, argv, env []string) string {
	var b strings.Builder
	if s.CWD != "" {
		fmt.Fprintf(&b, "cd %s && ", shellQuote(s.CWD))
	}
	if cfg := configDir(env); cfg != "" {
		fmt.Fprintf(&b, "CLAUDE_CONFIG_DIR=%s ", shellQuote(cfg))
	} else {
		b.WriteString("env -u CLAUDE_CONFIG_DIR ")
	}
	b.WriteString(shellQuote(bin))
	for _, a := range argv[1:] {
		b.WriteByte(' ')
		b.WriteString(shellQuote(a))
	}
	return b.String()
}

// kittyArgs builds the kitty command line that opens the session.
//
// kitty-window uses --single-instance with its own --instance-group=csess (no
// remote control), so repeated resumes share one kitty process/Dock icon
// instead of piling up a new one per resume, while --instance-group still
// keeps it out of whatever kitty instance csess was run from (e.g. one
// hosting claude-top): that instance is a different group (or none), so this
// never lands there as a tab. Closing one csess window still doesn't close
// the others — they're independent OS windows within the shared process —
// but if that shared process itself dies, all csess windows go with it; that
// first-window-crashes-all-die risk is the tradeoff for one Dock icon.
// kitty-tab needs an existing
// instance, so it uses `kitty @ launch --type=tab` over the remote-control
// socket (listen, normally $KITTY_LISTEN_ON); without one it also falls back to
// a fresh kitty process. remote reports whether the args use remote control.
//
// The child inherits kitty's environment, not ours, and kitty started from the
// Dock/Alfred has launchd's bare PATH (no /opt/homebrew/bin), which breaks the
// statusLine command (node, jq). So our PATH is passed through explicitly.
//
// No --title: it pins the OS window title, so renaming the tab/window later
// never reaches macOS (window switchers keep showing the old name).
func kittyArgs(mode, listen string, s *Session, bin string, argv, env []string) (args []string, remote bool) {
	cfg := configDir(env)
	path := envValue(env, "PATH")
	if mode == openKittyTab && listen != "" {
		args := []string{"kitty", "@", "--to", listen, "launch", "--type=tab"}
		if s.CWD != "" {
			args = append(args, "--cwd="+s.CWD)
		}
		if cfg != "" {
			args = append(args, "--env=CLAUDE_CONFIG_DIR="+cfg)
		} else {
			args = append(args, "--env=CLAUDE_CONFIG_DIR") // bare name removes it
		}
		if path != "" {
			args = append(args, "--env=PATH="+path)
		}
		return append(append(args, bin), argv[1:]...), true
	}
	args = []string{"kitty", "--single-instance", "--instance-group=csess"}
	if s.CWD != "" {
		args = append(args, "--directory="+s.CWD)
	}
	args = append(args, "env", "-u", "CLAUDE_CONFIG_DIR")
	if path != "" {
		args = append(args, "PATH="+path)
	}
	if cfg != "" {
		args = append(args, "CLAUDE_CONFIG_DIR="+cfg)
	}
	return append(append(args, bin), argv[1:]...), false
}

// openSession resumes s according to mode. It only returns on error, or
// after handing the session to another process. If the session is already
// running it is focused instead. With useTmux (and tmux installed), here and
// kitty modes run claude inside a new tmux session (see tmux.go).
//
// With fresh, a new session is started from s's claude-mem summary instead
// (see sessionCmd), even if s is still running.
func openSession(mode string, useTmux bool, s *Session, fresh bool) error {
	return openSessionWithAgent(mode, useTmux, s, fresh, "")
}

func openSessionWithAgent(mode string, useTmux bool, s *Session, fresh bool, agent string) error {
	sameAgent := agent == ""
	if agent != "" {
		if a, ok := agentByID(agent); ok {
			sameAgent = a.Profile == s.Profile || s.Profile == ""
		}
	}
	if st := runningSession(s.ID); st != nil && !fresh && sameAgent {
		return focusRunning(st, mode, s)
	}
	bin, argv, env := sessionCmdForAgent(s, fresh, agent)
	tb := ""
	if useTmux {
		tb = tmuxBin()
	}
	switch mode {
	case "", openHere:
		// inside tmux already: run in place, like cwk/cpr
		if tb != "" && os.Getenv("TMUX") == "" {
			args := tmuxNewArgs(tmuxSessionName(s, time.Now()), s, bin, argv, env)
			fmt.Printf("%s %s session %s in tmux…\n", verb(fresh), s.Profile, s.ID)
			return syscall.Exec(tb, args, env)
		}
		if s.CWD != "" {
			if err := os.Chdir(s.CWD); err != nil {
				fmt.Fprintf(os.Stderr, "csess: cannot cd to %s: %v (resume may fail)\n", s.CWD, err)
			}
		}
		fmt.Printf("%s %s session %s…\n", verb(fresh), s.Profile, s.ID)
		return syscall.Exec(bin, argv, env)
	case openKittyWindow, openKittyTab:
		kbin, err := exec.LookPath("kitty")
		if err != nil {
			kbin = "/Applications/kitty.app/Contents/MacOS/kitty"
		}
		var args []string
		var remote bool
		if tb != "" {
			// the new kitty window is a fresh terminal: never nested
			targv := tmuxNewArgs(tmuxSessionName(s, time.Now()), s, bin, argv, env)
			args, remote = kittyArgs(mode, os.Getenv("KITTY_LISTEN_ON"), s, tb, targv, env)
		} else {
			args, remote = kittyArgs(mode, os.Getenv("KITTY_LISTEN_ON"), s, bin, argv, env)
		}
		cmd := exec.Command(kbin, args[1:]...)
		cmd.Env = envWithout("TMUX", "TMUX_PANE")
		if remote {
			out, err := cmd.CombinedOutput()
			if err != nil {
				return fmt.Errorf("kitty: %v: %s", err, strings.TrimSpace(string(out)))
			}
			return nil
		}
		// Fresh kitty process: detach it into its own session so it outlives
		// csess and the terminal csess ran in.
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err := cmd.Start(); err != nil {
			return fmt.Errorf("kitty: %w", err)
		}
		return cmd.Process.Release()
	default:
		return openCustom(mode, s, bin, argv, env)
	}
}

// openCustom runs mode as an sh command. The session is passed in env:
// CSESS_CMD (full resume line, ready for `sh -c`), CSESS_ID, CSESS_CWD,
// CSESS_PROFILE, CSESS_CONFIG_DIR ("" = default profile).
func openCustom(mode string, s *Session, bin string, argv, env []string) error {
	cmd := exec.Command("sh", "-c", mode)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	cmd.Env = append(os.Environ(),
		"CSESS_CMD="+shellLine(s, bin, argv, env),
		"CSESS_ID="+s.ID,
		"CSESS_CWD="+s.CWD,
		"CSESS_PROFILE="+s.Profile,
		"CSESS_CONFIG_DIR="+configDir(env),
	)
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("-open command: %w", err)
	}
	return nil
}

func verb(fresh bool) string {
	if fresh {
		return "continuing (new session from uteke summary of)"
	}
	return "resuming"
}
