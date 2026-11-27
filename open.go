package main

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
)

// Open modes for -open. Anything else is a shell command (see openCustom).
const (
	openHere        = "here"
	openKittyWindow = "kitty-window"
	openKittyTab    = "kitty-tab"
)

// configDir returns the CLAUDE_CONFIG_DIR value resumeCmd set, or "" for the default profile.
func configDir(env []string) string {
	for _, e := range env {
		if v, ok := strings.CutPrefix(e, "CLAUDE_CONFIG_DIR="); ok {
			return v
		}
	}
	return ""
}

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

// kittyArgs builds the kitty command line that opens the session in a new
// kitty OS window or tab. With a remote-control socket (listen, normally
// $KITTY_LISTEN_ON) it uses `kitty @ launch`, which can also do tabs;
// without one it falls back to `kitty --single-instance` (always a window).
func kittyArgs(mode, listen string, s *Session, bin string, argv, env []string) []string {
	cfg := configDir(env)
	title := "claude " + s.Profile
	if listen != "" {
		typ := "os-window"
		if mode == openKittyTab {
			typ = "tab"
		}
		args := []string{"kitty", "@", "--to", listen, "launch", "--type=" + typ, "--title=" + title}
		if s.CWD != "" {
			args = append(args, "--cwd="+s.CWD)
		}
		if cfg != "" {
			args = append(args, "--env=CLAUDE_CONFIG_DIR="+cfg)
		} else {
			args = append(args, "--env=CLAUDE_CONFIG_DIR") // bare name removes it
		}
		return append(append(args, bin), argv[1:]...)
	}
	args := []string{"kitty", "--single-instance", "--title=" + title}
	if s.CWD != "" {
		args = append(args, "--directory="+s.CWD)
	}
	args = append(args, "env", "-u", "CLAUDE_CONFIG_DIR")
	if cfg != "" {
		args = append(args, "CLAUDE_CONFIG_DIR="+cfg)
	}
	return append(append(args, bin), argv[1:]...)
}

// openSession resumes s according to mode. It only returns on error, or
// after handing the session to another process.
func openSession(mode string, s *Session) error {
	bin, argv, env := resumeCmd(s)
	switch mode {
	case "", openHere:
		if s.CWD != "" {
			if err := os.Chdir(s.CWD); err != nil {
				fmt.Fprintf(os.Stderr, "csess: cannot cd to %s: %v (resume may fail)\n", s.CWD, err)
			}
		}
		fmt.Printf("resuming %s session %s…\n", s.Profile, s.ID)
		return syscall.Exec(bin, argv, env)
	case openKittyWindow, openKittyTab:
		kbin, err := exec.LookPath("kitty")
		if err != nil {
			kbin = "/Applications/kitty.app/Contents/MacOS/kitty"
		}
		args := kittyArgs(mode, os.Getenv("KITTY_LISTEN_ON"), s, bin, argv, env)
		out, err := exec.Command(kbin, args[1:]...).CombinedOutput()
		if err != nil {
			return fmt.Errorf("kitty: %v: %s", err, strings.TrimSpace(string(out)))
		}
		return nil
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
