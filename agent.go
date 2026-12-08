package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

type agentChoice struct {
	id   string // "cwk", "cpr", "agy"
	name string
}

var agentChoices = []agentChoice{
	{"cwk", "Claude (work)"},
	{"cpr", "Claude (personal)"},
	{"agy", "Antigravity"},
}

func defaultLastAgentPath() string {
	return filepath.Join(home, ".local", "state", "csess", "last-agent")
}

func loadLastAgent(path string) int {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	id := strings.TrimSpace(string(b))
	for i, a := range agentChoices {
		if a.id == id {
			return i
		}
	}
	return 0
}

// sessionAgent returns the agentChoices index of the agent s was last run
// with (its profile), or -1 when the profile maps to no choice.
func sessionAgent(s *Session) int {
	if s == nil {
		return -1
	}
	id := map[string]string{"work": "cwk", "personal": "cpr", "agy": "agy"}[s.Profile]
	for i, a := range agentChoices {
		if a.id == id {
			return i
		}
	}
	return -1
}

func saveLastAgent(path, id string) {
	if path == "" || id == "" {
		return
	}
	os.MkdirAll(filepath.Dir(path), 0o755)
	os.WriteFile(path, []byte(id+"\n"), 0o644)
}

func (m model) updateAgentPick(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc", "q":
		m.pickingAgent = false
	case "ctrl+c":
		return m, tea.Quit
	case "up", "ctrl+p", "ctrl+k", "k":
		m.agentPick = (m.agentPick - 1 + len(agentChoices)) % len(agentChoices)
	case "down", "ctrl+n", "ctrl+j", "j":
		m.agentPick = (m.agentPick + 1) % len(agentChoices)
	case "enter":
		return m.confirmAgent(m.agentPick)
	default:
		if k := msg.String(); len(k) == 1 && k[0] >= '1' && int(k[0]-'1') < len(agentChoices) {
			return m.confirmAgent(int(k[0] - '1'))
		}
	}
	return m, nil
}

func (m model) confirmAgent(idx int) (tea.Model, tea.Cmd) {
	m.pickingAgent = false
	if len(m.shown) == 0 {
		return m, nil
	}
	m.chosen = m.shown[m.cursor].S
	m.chosenAgent = agentChoices[idx].id
	saveLastAgent(m.lastAgentPath, m.chosenAgent)
	return m, tea.Quit
}

func (m model) agentView() string {
	lines := []string{sSelTitle.Render("Open with agent"), ""}
	for i, a := range agentChoices {
		mark := "  "
		if i == m.agentMark {
			mark = "• "
		}
		line := fmt.Sprintf("%s%d  %-4s %s", mark, i+1, a.id, a.name)
		if i == m.agentPick {
			lines = append(lines, sBar.Render("▌")+sSelTitle.Render(line))
		} else {
			lines = append(lines, " "+line)
		}
	}
	lines = append(lines, "", sMuted.Render("↑↓ move · enter/1-3 pick · esc cancel"))
	return lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(lipgloss.Color("8")).
		Padding(0, 2).Render(strings.Join(lines, "\n"))
}

// sessionCmdForAgent builds (bin, argv, env) for opening s with agent ("cwk", "cpr", "agy", or "" for default).
func sessionCmdForAgent(s *Session, fresh bool, agent string) (string, []string, []string) {
	if agent == "" {
		return sessionCmd(s, fresh)
	}
	if agent == "agy" {
		bin, err := exec.LookPath("agy")
		if err != nil {
			bin = filepath.Join(home, ".nix-profile", "bin", "agy")
		}
		var env []string
		for _, e := range os.Environ() {
			if !strings.HasPrefix(e, "CLAUDE_CONFIG_DIR=") {
				env = append(env, e)
			}
		}
		argv := []string{"agy"}
		if !fresh && s.Profile == "agy" && s.ID != "" {
			argv = []string{"agy", "-r", s.ID}
		} else if hp := handoffPrompt(s); hp != "" {
			argv = []string{"agy", "-i", hp}
		}
		return bin, argv, env
	}

	// cwk / cpr -> map to target Claude profile dir
	targetDir := s.ProfileDir
	switch agent {
	case "cwk":
		targetDir = knownProfiles["work"]
	case "cpr":
		targetDir = knownProfiles["personal"]
	}

	bin, err := exec.LookPath("claude")
	if err != nil {
		bin = filepath.Join(home, ".local", "bin", "claude")
	}
	var env []string
	for _, e := range os.Environ() {
		if !strings.HasPrefix(e, "CLAUDE_CONFIG_DIR=") {
			env = append(env, e)
		}
	}
	if filepath.Clean(targetDir) != filepath.Clean(knownProfiles["default"]) {
		env = append(env, "CLAUDE_CONFIG_DIR="+targetDir)
	}

	sameProfile := s.Profile != "agy" && filepath.Clean(targetDir) == filepath.Clean(s.ProfileDir)
	if !fresh && sameProfile {
		return bin, []string{"claude", "--resume", s.ID}, env
	}
	if hp := handoffPrompt(s); hp != "" {
		return bin, []string{"claude", hp}, env
	}
	return bin, []string{"claude"}, env
}

// handoffPrompt builds a cross-agent continuation prompt: claude-mem summary
// when available, otherwise a compact digest of the session title, recent
// prompts, last reply, and transcript path.
func handoffPrompt(s *Session) string {
	if s == nil {
		return ""
	}
	if s.mem != nil {
		return freshPrompt(s)
	}
	if len(s.Prompts) == 0 && s.LastReply == "" {
		return ""
	}
	origin := "Claude Code"
	if s.Profile == "agy" {
		origin = "Antigravity"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Continue the work of an earlier %s session %q (id %s).", origin, s.Headline(), s.ID)
	if s.Path != "" {
		fmt.Fprintf(&b, "\nTranscript: %s", s.Path)
	}
	if len(s.Prompts) > 0 {
		start := max(0, len(s.Prompts)-5)
		b.WriteString("\n\nRecent user requests:")
		for _, pr := range s.Prompts[start:] {
			fmt.Fprintf(&b, "\n- %s", clip(oneLine(pr), 240))
		}
	}
	if r := strings.TrimSpace(s.LastReply); r != "" {
		fmt.Fprintf(&b, "\n\nLast assistant reply:\n%s", clip(r, 1500))
	}
	b.WriteString("\n\nBriefly confirm where things stand and wait for my next instruction.")
	return b.String()
}
