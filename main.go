// csess: search recent Claude Code sessions across profiles and resume one.
package main

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

var home, _ = os.UserHomeDir()

var knownProfiles = map[string]string{
	"default":  filepath.Join(home, ".claude"),
	"work":     filepath.Join(home, ".claude-work"),
	"personal": filepath.Join(home, ".claude-personal"),
}

var (
	cAccent  = lipgloss.AdaptiveColor{Light: "#5A3FC0", Dark: "#B4A2FF"}
	cMuted   = lipgloss.AdaptiveColor{Light: "#6B6B6B", Dark: "#8A8A8A"}
	cWork    = lipgloss.AdaptiveColor{Light: "#0A6E8A", Dark: "#6FC8E6"}
	cPersonl = lipgloss.AdaptiveColor{Light: "#8A5A0A", Dark: "#E6B86F"}

	sTitle    = lipgloss.NewStyle().Bold(true)
	sSelTitle = lipgloss.NewStyle().Bold(true).Foreground(cAccent)
	sMuted    = lipgloss.NewStyle().Foreground(cMuted)
	sHeading  = lipgloss.NewStyle().Bold(true).Foreground(cAccent)
	sBar      = lipgloss.NewStyle().Foreground(cAccent)
	sErr      = lipgloss.NewStyle().Foreground(lipgloss.AdaptiveColor{Light: "#B00020", Dark: "#FF8A80"})
)

func profileStyle(name string) lipgloss.Style {
	switch name {
	case "work":
		return lipgloss.NewStyle().Foreground(cWork)
	case "personal":
		return lipgloss.NewStyle().Foreground(cPersonl)
	}
	return sMuted
}

type model struct {
	all      []*Session
	engine   *Engine
	shown    []*Session
	profiles []string // filter cycle: "" = all
	pf       int
	input    textinput.Model
	vp       viewport.Model
	cursor   int
	offset   int
	w, h     int
	previewd string
	chosen   *Session

	// AI search (ctrl+s) via aichat
	aiModel  string
	aiSeq    int // bumped per request; stale replies are dropped
	aiBusy   bool
	aiActive bool       // list shows aiHits instead of keyword matches
	aiHits   []*Session // ranked, all profiles
	aiQuery  string
	aiErr    string
	aiDelay  time.Duration         // auto AI search after typing pause; 0 = off
	typeSeq  int                   // bumped per edit; debounce ticks compare it
	aiCache  map[string][]*Session // query -> hits
}

// typingPausedMsg fires aiDelay after an edit; stale if seq != typeSeq.
type typingPausedMsg struct{ seq int }

const aiAutoMinChars = 3

func newModel(all []*Session, profiles []Profile, aiModel string, aiDelay time.Duration) model {
	ti := textinput.New()
	ti.Placeholder = "search titles, prompts, dirs…"
	ti.Prompt = "❯ "
	ti.PromptStyle = sSelTitle
	ti.Focus()
	pf := []string{""}
	for _, p := range profiles {
		pf = append(pf, p.Name)
	}
	m := model{all: all, profiles: pf, input: ti, engine: NewEngine(all), aiModel: aiModel, aiDelay: aiDelay, aiCache: map[string][]*Session{}}
	m.refilter()
	return m
}

func (m *model) refilter() {
	q := m.input.Value()
	want := m.profiles[m.pf]
	m.shown = m.shown[:0]
	var src []*Session
	if m.aiActive {
		src = m.aiHits
	} else {
		src = m.engine.Search(q, time.Now())
	}
	for _, s := range src {
		if want == "" || s.Profile == want {
			m.shown = append(m.shown, s)
		}
	}
	if m.cursor >= len(m.shown) {
		m.cursor = max(0, len(m.shown)-1)
	}
	m.clampOffset()
	m.syncPreview()
}

func (m model) listWidth() int  { return max(34, m.w*2/5) }
func (m model) bodyHeight() int { return max(1, m.h-3) }
func (m model) visibleRows() int {
	return max(1, m.bodyHeight()/3)
}

func (m *model) clampOffset() {
	v := m.visibleRows()
	if m.cursor < m.offset {
		m.offset = m.cursor
	}
	if m.cursor >= m.offset+v {
		m.offset = m.cursor - v + 1
	}
	if m.offset < 0 {
		m.offset = 0
	}
}

func (m *model) syncPreview() {
	if m.w == 0 {
		return
	}
	if len(m.shown) == 0 {
		msg := "no sessions match · ctrl+s to ask AI"
		if m.aiActive {
			msg = "AI found no matching sessions · esc to go back"
		}
		m.vp.SetContent(sMuted.Render(msg))
		m.previewd = ""
		return
	}
	s := m.shown[m.cursor]
	key := s.Profile + s.ID
	if key == m.previewd {
		return
	}
	m.previewd = key
	m.vp.SetContent(renderPreview(s, m.vp.Width))
	m.vp.GotoTop()
}

func (m model) Init() tea.Cmd { return textinput.Blink }

func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.w, m.h = msg.Width, msg.Height
		m.vp.Width = max(10, m.w-m.listWidth()-3)
		m.vp.Height = m.bodyHeight()
		m.input.Width = max(10, m.w-30)
		m.previewd = ""
		m.clampOffset()
		m.syncPreview()
		return m, nil
	case typingPausedMsg:
		if msg.seq != m.typeSeq || m.aiBusy || m.aiActive {
			return m, nil
		}
		if len([]rune(strings.TrimSpace(m.input.Value()))) < aiAutoMinChars {
			return m, nil
		}
		return m.startAI()
	case aiResultMsg:
		if msg.seq != m.aiSeq {
			return m, nil // superseded
		}
		m.aiBusy = false
		if msg.err != nil {
			m.aiErr = msg.err.Error()
			return m, nil
		}
		m.aiCache[m.aiQuery] = msg.hits
		m.aiActive, m.aiHits = true, msg.hits
		m.cursor, m.offset = 0, 0
		m.refilter()
		return m, nil
	case tea.KeyMsg:
		switch msg.String() {
		case "ctrl+c":
			return m, tea.Quit
		case "ctrl+s":
			return m.startAI()
		case "esc":
			if m.aiBusy || m.aiActive || m.aiErr != "" {
				m.cancelAI()
				m.refilter()
				return m, nil
			}
			if m.input.Value() != "" {
				m.input.SetValue("")
				m.refilter()
				return m, nil
			}
			return m, tea.Quit
		case "enter":
			if len(m.shown) > 0 {
				m.chosen = m.shown[m.cursor]
				return m, tea.Quit
			}
			return m, nil
		case "up", "ctrl+p", "ctrl+k":
			m.move(-1)
			return m, nil
		case "down", "ctrl+n", "ctrl+j":
			m.move(1)
			return m, nil
		case "pgup":
			m.move(-m.visibleRows())
			return m, nil
		case "pgdown":
			m.move(m.visibleRows())
			return m, nil
		case "tab":
			m.pf = (m.pf + 1) % len(m.profiles)
			m.refilter()
			return m, nil
		case "shift+tab":
			m.pf = (m.pf - 1 + len(m.profiles)) % len(m.profiles)
			m.refilter()
			return m, nil
		case "ctrl+d":
			m.vp.HalfPageDown()
			return m, nil
		case "ctrl+u":
			m.vp.HalfPageUp()
			return m, nil
		}
	case tea.MouseMsg:
		var cmd tea.Cmd
		m.vp, cmd = m.vp.Update(msg)
		return m, cmd
	}
	before := m.input.Value()
	var cmd tea.Cmd
	m.input, cmd = m.input.Update(msg)
	if m.input.Value() != before {
		m.cancelAI()
		m.cursor, m.offset = 0, 0
		m.refilter()
		if m.aiDelay > 0 {
			m.typeSeq++
			seq := m.typeSeq
			cmd = tea.Batch(cmd, tea.Tick(m.aiDelay, func(time.Time) tea.Msg { return typingPausedMsg{seq} }))
		}
	}
	return m, cmd
}

// startAI sends the current query to aichat over every loaded session.
func (m model) startAI() (tea.Model, tea.Cmd) {
	q := strings.TrimSpace(m.input.Value())
	if q == "" {
		m.aiErr = "type a question first, then ctrl+s"
		return m, nil
	}
	if _, err := exec.LookPath("aichat"); err != nil {
		m.aiErr = "aichat not found in PATH"
		return m, nil
	}
	m.aiSeq++
	m.aiErr, m.aiQuery = "", q
	if hits, ok := m.aiCache[q]; ok {
		m.aiActive, m.aiHits = true, hits
		m.cursor, m.offset = 0, 0
		m.refilter()
		return m, nil
	}
	m.aiBusy = true
	return m, aiSearchCmd(m.aiSeq, m.aiModel, q, m.all)
}

// cancelAI leaves AI mode and drops any in-flight reply.
func (m *model) cancelAI() {
	if m.aiBusy {
		m.aiSeq++
	}
	m.aiBusy, m.aiActive, m.aiHits, m.aiErr = false, false, nil, ""
}

func (m *model) move(d int) {
	if len(m.shown) == 0 {
		return
	}
	m.cursor = min(max(0, m.cursor+d), len(m.shown)-1)
	m.clampOffset()
	m.syncPreview()
}

func (m model) View() string {
	if m.w == 0 {
		return ""
	}
	pf := m.profiles[m.pf]
	if pf == "" {
		pf = "all"
	}
	chip := profileStyle(m.profiles[m.pf]).Bold(true).Render("[" + pf + "]")
	count := sMuted.Render(fmt.Sprintf("%d/%d", len(m.shown), len(m.all)))
	status := ""
	switch {
	case m.aiBusy:
		status = "  " + sSelTitle.Render("✦ asking aichat…")
	case m.aiErr != "":
		status = "  " + sErr.Render("✦ "+m.aiErr)
	case m.aiActive:
		status = "  " + sSelTitle.Render("✦ AI ranked")
	}
	header := lipgloss.JoinHorizontal(lipgloss.Top, m.input.View(), "  ", chip, " ", count, status)
	header = ansi.Truncate(header, m.w, "")

	lw := m.listWidth()
	var rows []string
	end := min(len(m.shown), m.offset+m.visibleRows())
	for i := m.offset; i < end; i++ {
		rows = append(rows, m.renderRow(m.shown[i], i == m.cursor, lw)...)
	}
	list := lipgloss.NewStyle().Width(lw).Height(m.bodyHeight()).MaxHeight(m.bodyHeight()).
		Render(strings.Join(rows, "\n"))
	sep := sMuted.Render(strings.Repeat("│\n", m.bodyHeight()-1) + "│")
	body := lipgloss.JoinHorizontal(lipgloss.Top, list, " ", sep, " ", m.vp.View())

	help := sMuted.Render("↑↓/^n^p move · type to search · ^s ask AI · tab profile · ^d/^u scroll preview · enter resume · esc clear/quit")
	return header + "\n\n" + body + "\n" + ansi.Truncate(help, m.w, "…")
}

func (m model) renderRow(s *Session, sel bool, w int) []string {
	bar := "  "
	ts := sTitle
	if sel {
		bar = sBar.Render("▌ ")
		ts = sSelTitle
	}
	title := ts.Render(ansi.Truncate(s.Title, w-3, "…"))
	meta := profileStyle(s.Profile).Render(s.Profile) + sMuted.Render(" · "+relTime(s.Updated)+" · "+shortPath(s.CWD))
	return []string{
		bar + title,
		bar + ansi.Truncate(meta, w-3, "…"),
		"",
	}
}

func renderPreview(s *Session, w int) string {
	wrap := lipgloss.NewStyle().Width(w)
	var b strings.Builder
	b.WriteString(wrap.Render(sSelTitle.Render(s.Title)) + "\n")
	b.WriteString(profileStyle(s.Profile).Render(s.Profile) + sMuted.Render(" · "+s.ID) + "\n")
	kv := func(k, v string) {
		if v != "" {
			b.WriteString(wrap.Render(sMuted.Render(k+" ")+v) + "\n")
		}
	}
	kv("dir    ", shortPath(s.CWD))
	kv("branch ", s.Branch)
	kv("started", s.Started.Local().Format("2006-01-02 15:04"))
	kv("updated", s.Updated.Local().Format("2006-01-02 15:04")+"  ("+relTime(s.Updated)+")")
	kv("prompts", fmt.Sprint(len(s.Prompts)))

	b.WriteString("\n" + sHeading.Render("Prompts") + "\n")
	for i, p := range s.Prompts {
		line := fmt.Sprintf("%2d. %s", i+1, clip(oneLine(p), 280))
		b.WriteString(wrap.Render(line) + "\n")
	}
	if s.LastReply != "" {
		b.WriteString("\n" + sHeading.Render("Last reply") + "\n")
		b.WriteString(wrap.Render(clip(s.LastReply, 2000)) + "\n")
	}
	return b.String()
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

func clip(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

func shortPath(p string) string {
	if home != "" && strings.HasPrefix(p, home) {
		return "~" + p[len(home):]
	}
	return p
}

func relTime(t time.Time) string {
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	case d < 14*24*time.Hour:
		return fmt.Sprintf("%dd ago", int(d.Hours()/24))
	}
	return t.Local().Format("Jan 2")
}

func parseProfiles(spec string) ([]Profile, error) {
	var out []Profile
	for _, part := range strings.Split(spec, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		name, dir, ok := strings.Cut(part, "=")
		if !ok {
			d, known := knownProfiles[name]
			if !known {
				return nil, fmt.Errorf("unknown profile %q (use name=dir)", name)
			}
			dir = d
		} else if strings.HasPrefix(dir, "~/") {
			dir = filepath.Join(home, dir[2:])
		}
		out = append(out, Profile{Name: name, Dir: dir})
	}
	return out, nil
}

// resumeCmd returns argv, env and dir to resume s with its own profile.
func resumeCmd(s *Session) (string, []string, []string) {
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
	if filepath.Clean(s.ProfileDir) != filepath.Clean(knownProfiles["default"]) {
		env = append(env, "CLAUDE_CONFIG_DIR="+s.ProfileDir)
	}
	return bin, []string{"claude", "--resume", s.ID}, env
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func main() {
	days := flag.Int("days", 14, "only sessions active in the last N days (0 = all)")
	profSpec := flag.String("profiles", "work,personal", "comma list of profiles: default, work, personal, or name=dir")
	showAll := flag.Bool("all", false, "include hidden projects (claude-mem observer sessions)")
	printOnly := flag.Bool("print", false, "print the resume command instead of running it")
	openMode := flag.String("open", envOr("CSESS_OPEN", openHere), "where to resume: here (exec in this terminal), kitty-window, kitty-tab, or a sh command run with $CSESS_CMD etc. (env CSESS_OPEN)")
	useTmux := flag.Bool("tmux", os.Getenv("CSESS_TMUX") != "0", "resume inside a new tmux session (survives the terminal quitting); a session that is already running is focused instead either way (env CSESS_TMUX=0 disables)")
	aiDelay := flag.Duration("ai-delay", 0, "also run AI search automatically after typing pauses this long, e.g. 700ms (0 = only on ctrl+s)")
	aiModel := flag.String("ai-model", os.Getenv("CSESS_AI_MODEL"), "aichat model for ctrl+s AI search (default: aichat's configured model; env CSESS_AI_MODEL)")
	buildIndex := flag.Bool("index", false, "summarize sessions via aichat into the index (respects -days, -profiles), then exit")
	noCache := flag.Bool("no-cache", false, "ignore and don't write the index at "+shortPath(defaultIndexPath()))
	flag.Parse()

	profiles, err := parseProfiles(*profSpec)
	if err != nil {
		fmt.Fprintln(os.Stderr, "csess:", err)
		os.Exit(2)
	}
	var ix *Index
	if !*noCache {
		ix = LoadIndex(defaultIndexPath())
	}
	opt := ScanOptions{IncludeHidden: *showAll, HiddenProjects: []string{"claude-mem-observer-sessions"}, Index: ix}
	if *days > 0 {
		opt.Since = time.Now().Add(-time.Duration(*days) * 24 * time.Hour)
	}
	sessions := Scan(profiles, opt)
	if err := ix.Save(); err != nil {
		fmt.Fprintln(os.Stderr, "csess: save index:", err)
	}
	if *buildIndex {
		if ix == nil {
			fmt.Fprintln(os.Stderr, "csess: -index needs the cache (drop -no-cache)")
			os.Exit(2)
		}
		if _, err := exec.LookPath("aichat"); err != nil {
			fmt.Fprintln(os.Stderr, "csess: aichat not found in PATH")
			os.Exit(1)
		}
		n, err := BuildSummaries(ix, sessions, *aiModel, os.Stderr)
		fmt.Fprintf(os.Stderr, "csess: %d sessions summarized\n", n)
		if err != nil {
			fmt.Fprintln(os.Stderr, "csess:", err)
			os.Exit(1)
		}
		return
	}
	if len(sessions) == 0 {
		fmt.Fprintln(os.Stderr, "csess: no sessions found")
		os.Exit(1)
	}

	res, err := tea.NewProgram(newModel(sessions, profiles, *aiModel, *aiDelay), tea.WithAltScreen(), tea.WithMouseCellMotion(), tea.WithOutput(os.Stderr)).Run()
	if err != nil {
		fmt.Fprintln(os.Stderr, "csess:", err)
		os.Exit(1)
	}
	s := res.(model).chosen
	if s == nil {
		return
	}
	if *printOnly {
		bin, argv, env := resumeCmd(s)
		fmt.Println(shellLine(s, bin, argv, env))
		return
	}
	if err := openSession(*openMode, *useTmux, s); err != nil {
		fmt.Fprintln(os.Stderr, "csess:", err)
		os.Exit(1)
	}
}
