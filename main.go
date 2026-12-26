// csess: search recent Claude Code sessions across profiles and resume one.
package main

import (
	"flag"
	"fmt"
	"hash/fnv"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

var home, _ = os.UserHomeDir()

var knownProfiles = buildKnownProfiles()

var (
	cAccent = lipgloss.AdaptiveColor{Light: "#5A3FC0", Dark: "#B4A2FF"}
	cMuted  = lipgloss.AdaptiveColor{Light: "#6B6B6B", Dark: "#8A8A8A"}

	sTitle    = lipgloss.NewStyle().Bold(true)
	sSelTitle = lipgloss.NewStyle().Bold(true).Foreground(cAccent)
	sMuted    = lipgloss.NewStyle().Foreground(cMuted)
	sHeading  = lipgloss.NewStyle().Bold(true).Foreground(cAccent)
	sBar      = lipgloss.NewStyle().Foreground(cAccent)
	sHit      = lipgloss.NewStyle().Bold(true).Underline(true).Foreground(lipgloss.AdaptiveColor{Light: "#9A5B00", Dark: "#FFD27A"})
	sErr      = lipgloss.NewStyle().Foreground(lipgloss.AdaptiveColor{Light: "#B00020", Dark: "#FF8A80"})
)

func profileStyle(name string) lipgloss.Style {
	if a, ok := agentForProfile(name); ok && a.Color != "" {
		return lipgloss.NewStyle().Foreground(lipgloss.Color(a.Color))
	}
	return sMuted
}

// badgeColors are for accounts with no color in the agent registry.
var badgeColors = []string{"#2563EB", "#BE185D", "#15803D", "#A16207", "#7E22CE", "#0E7490"}

// accountBadge is the account name on its own color, padded to at least w
// columns so titles line up. The name is never cut.
func accountBadge(name string, w int) string {
	bg := ""
	if a, ok := agentForProfile(name); ok {
		bg = a.Color
	}
	if bg == "" {
		h := fnv.New32a()
		h.Write([]byte(name))
		bg = badgeColors[h.Sum32()%uint32(len(badgeColors))]
	}
	label := " " + name + " "
	label += strings.Repeat(" ", max(0, w-lipgloss.Width(label)))
	return lipgloss.NewStyle().Bold(true).Background(lipgloss.Color(bg)).Foreground(badgeText(bg)).Render(label)
}

// badgeText is black or white, whichever contrasts more with the #RRGGBB bg.
func badgeText(bg string) lipgloss.Color {
	var rgb [3]uint8
	if _, err := fmt.Sscanf(bg, "#%02x%02x%02x", &rgb[0], &rgb[1], &rgb[2]); err != nil {
		return "#FFFFFF"
	}
	var l float64
	for i, weight := range []float64{0.2126, 0.7152, 0.0722} {
		c := float64(rgb[i]) / 255
		if c <= 0.04045 {
			c /= 12.92
		} else {
			c = math.Pow((c+0.055)/1.055, 2.4)
		}
		l += weight * c
	}
	if l > 0.179 {
		return "#000000"
	}
	return "#FFFFFF"
}

// badgeWidth fits the longest account name in use.
func (m model) badgeWidth() int {
	w := 0
	for _, p := range m.profiles {
		if p != "" && p != pinnedFilter {
			w = max(w, lipgloss.Width(p)+2)
		}
	}
	return w
}

type model struct {
	all      []*Session
	engine   *Engine
	shown    []Row    // results: topics, or whole sessions
	profiles []string // filter cycle: "" = all
	pf       int
	input    textinput.Model
	vp       viewport.Model
	cursor   int
	offset   int
	w, h     int
	previewd string
	chosen   *Session
	fresh    bool // ctrl+o: start a new session seeded from claude-mem

	sem       *Semantic    // local meaning search; nil = keywords only
	byMeaning map[Row]bool // shown rows found only by meaning (≈)
	explain   *Explainer   // why shown sessions match the query; nil = no query
	note      string       // one-line message in the header

	engineGen  int     // bumped per engine build; older builds are dropped
	initEngine tea.Cmd // the first build (gen 0), started by Init

	titler  *Titler // names topics with a local model; nil = first-prompt titles
	titleCh chan titleMsg
	titling int // topics still being named

	pins          Pins
	pinsPath      string
	since         time.Time       // with an empty search, list only sessions updated since (zero = all)
	renaming      *Session        // ctrl+r: session whose title is being edited
	sortBy        int             // index into sortModes (ctrl+s)
	normalMode    bool            // vim normal mode (esc): j/k move cursor
	sorting       bool            // the sort picker is open
	sortPick      int             // its cursor
	pickingAgent  bool            // the agent picker is open (enter)
	agentPick     int             // its cursor
	agentMark     int             // agent the selected session last used (• in picker)
	lastAgent     int             // previous agent index
	lastAgentPath string          // ~/.local/state/csess/last-agent
	chosenAgent   string          // selected agent: cwk, cpr, agy
	pinsOff       bool            // ctrl+g: pinned sessions don't float to the top
	showPreview   bool            // ctrl+e: the preview pane (off: rows take the full width)
	rename        textinput.Model // the title editor

	// background loading (Init): uteke memory, then embeddings
	utekeCfg    UtekeConfig
	memCache    string
	loadSem     func([]*Session) (*Semantic, error) // nil = meaning search off
	loadStart   time.Time
	loadLog     string // CSESS_TRACE timings
	semQuerySeq int    // debounce counter for async query embeddings
}

func newModel(all []*Session, profiles []Profile, engine *Engine, sem *Semantic) model {
	ti := textinput.New()
	ti.Placeholder = `search titles, prompts, dirs…  "exact text"`
	ti.Prompt = "❯ "
	ti.PromptStyle = sSelTitle
	ti.Focus()
	pf := []string{"", pinnedFilter}
	for _, p := range profiles {
		pf = append(pf, p.Name)
	}
	m := model{all: all, profiles: pf, input: ti, engine: engine, sem: sem, loadStart: time.Now(), pins: Pins{}, pinsOff: true, showPreview: true}
	m.refilter()
	return m
}

func (m *model) refilter() {
	q := m.input.Value()
	want := m.profiles[m.pf]
	m.shown = m.shown[:0]
	var src []Row
	perfect := 0
	m.byMeaning, m.explain = nil, nil
	if m.engine == nil { // still indexing: the list in time order, unsearched
		for _, s := range m.all {
			src = append(src, Row{s, -1})
		}
	} else {
		src, m.byMeaning = m.engine.Rows(q, time.Now(), m.sem)
		perfect = m.engine.Perfect()
		m.explain = m.engine.Explainer(q)
	}
	empty := strings.TrimSpace(q) == ""
	if m.sortBy > 0 {
		sortModes[m.sortBy].sort(src)
		perfect = 0 // groups don't apply outside relevance order
	}
	if m.pinsOff {
		// pins sort like any other row
	} else if k := perfect; k > 0 && k <= len(src) {
		// pins lead within their group: a pinned partial hit must not
		// bury a row that matches every word
		src = append(pinnedRowsFirst(slices.Clone(src[:k]), m.pins, false), pinnedRowsFirst(src[k:], m.pins, false)...)
	} else {
		src = pinnedRowsFirst(src, m.pins, empty && m.sortBy == 0)
	}
	for _, r := range src {
		_, pinned := m.pins[r.S.ID]
		if empty && !pinned && r.S.Updated.Before(m.since) {
			continue
		}
		if want == "" || r.S.Profile == want || want == pinnedFilter && pinned {
			m.shown = append(m.shown, r)
		}
	}
	if m.cursor >= len(m.shown) {
		m.cursor = max(0, len(m.shown)-1)
	}
	m.clampOffset()
	m.syncPreview()
}

const pinnedFilter = "📌" // the tab filter cycle's pinned-only entry

// minPreviewWidth is the narrowest terminal that still shows the preview
// pane; below it ctrl+e has no effect and rows keep the full width.
const minPreviewWidth = 110

func (m model) previewVisible() bool { return m.showPreview && m.w >= minPreviewWidth }

// rowLines: with the preview, title / why / meta / gap; without it
// title / meta + why / gap.
func (m model) rowLines() int {
	if m.previewVisible() {
		return 4
	}
	return 3
}

func (m model) listWidth() int {
	if !m.previewVisible() {
		return m.w
	}
	return max(34, m.w*2/5)
}
func (m model) bodyHeight() int { return max(1, m.h-3) }
func (m model) visibleRows() int {
	return max(1, m.bodyHeight()/m.rowLines())
}

// layout sizes the preview for the current width and toggle.
func (m *model) layout() {
	m.vp.Width = max(10, m.w-m.listWidth()-3)
	m.vp.Height = m.bodyHeight()
	m.previewd = ""
	m.clampOffset()
	m.syncPreview()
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
	if m.w == 0 || !m.previewVisible() {
		return
	}
	if len(m.shown) == 0 {
		m.vp.SetContent(sMuted.Render("no sessions match"))
		m.previewd = ""
		return
	}
	r := m.shown[m.cursor]
	key := fmt.Sprintf("%s%s\x00%d\x00%s", r.S.Profile, r.S.ID, r.Topic, m.input.Value())
	if key == m.previewd {
		return
	}
	m.previewd = key
	m.vp.SetContent(m.renderPreview(r, m.vp.Width))
	m.vp.GotoTop()
}

type engineMsg struct {
	e   *Engine
	gen int
}

// rebuildEngine indexes a snapshot of the sessions off the UI goroutine
// (~80ms with Claude's replies included).
func (m *model) rebuildEngine() tea.Cmd {
	m.engineGen++
	gen, docs, snap := m.engineGen, m.all, snapshot(m.all)
	return func() tea.Msg { return engineMsg{buildEngine(docs, snap), gen} }
}

type memMsg struct {
	ms  map[string]*Mem
	err error
}

type semMsg struct {
	sem    *Semantic
	err    error
	topics [][]Topic // per m.all, split from the exchange vectors
}

// startTitles applies cached topic titles and starts naming the rest,
// newest sessions first, off the UI goroutine.
func (m *model) startTitles() tea.Cmd {
	if m.titler == nil || m.titleCh != nil {
		return nil
	}
	var jobs []titleJob
	for _, s := range m.all {
		if len(s.topics) < 2 {
			continue
		}
		var c *Session
		for i, tp := range s.topics {
			key := topicKey(s, tp)
			if t, ok := m.titler.Cached(key); ok {
				s.topics[i].Title, s.topics[i].Named = t, true
				continue
			}
			if c == nil {
				cp := *s
				cp.topics = nil
				c = &cp
			}
			jobs = append(jobs, titleJob{s: c, orig: s, tp: tp, key: key})
		}
	}
	m.previewd = ""
	m.refilter()
	if len(jobs) == 0 {
		return nil
	}
	par := 4
	if len(m.titler.ends) > 0 && m.titler.ends[0].Parallel > 0 {
		par = min(16, m.titler.ends[0].Parallel)
	}
	m.titleCh, m.titling = make(chan titleMsg, 16), len(jobs)
	go m.titler.runTitles(jobs, par, m.titleCh)
	return waitTitle(m.titleCh)
}

func (m model) Init() tea.Cmd { return tea.Batch(textinput.Blink, m.readMem(), m.initEngine) }

// readMem re-reads uteke off the UI goroutine and refreshes the cache file.
func (m model) readMem() tea.Cmd {
	if m.utekeCfg.BaseURL == "" {
		return func() tea.Msg { return memMsg{} }
	}
	ss, cfg, cache := m.all, m.utekeCfg, m.memCache
	return func() tea.Msg {
		ms, err := ReadUteke(cfg, ss)
		if err == nil && ms != nil && cache != "" {
			saveMemCache(cache, ms)
		}
		return memMsg{ms, err}
	}
}

// loadSemantic embeds sessions off the UI goroutine. It starts after the
// claude-mem refresh is applied, so nothing writes the sessions meanwhile.
func (m model) loadSemantic() tea.Cmd {
	if m.loadSem == nil {
		return nil
	}
	load, ss, snap := m.loadSem, m.all, snapshot(m.all)
	return func() tea.Msg {
		sem, err := load(snap)
		var topics [][]Topic
		if sem != nil { // vectors were keyed by the copies
			vecs := make(map[*Session][][]float32, len(ss))
			topics = make([][]Topic, len(ss))
			for i, c := range snap {
				vs := sem.vecs[c]
				vecs[ss[i]] = vs
				if len(vs) > 1 {
					topics[i] = splitTopics(c, vs[1:])
				}
			}
			sem.vecs = vecs
		}
		return semMsg{sem, err, topics}
	}
}

func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case engineMsg:
		if msg.gen == m.engineGen {
			m.engine = msg.e
			m.previewd = ""
			m.refilter()
			m.loadLog += fmt.Sprintf("\ncsess: search index %6.1fms after start", float64(time.Since(m.loadStart).Microseconds())/1000)
		}
		return m, nil
	case memMsg:
		m.loadLog += fmt.Sprintf("csess: uteke %6.1fms after start", float64(time.Since(m.loadStart).Microseconds())/1000)
		switch {
		case msg.err != nil:
			m.note = "uteke ignored: " + msg.err.Error()
		case msg.ms != nil:
			changed := false
			for _, s := range m.all {
				if !reflect.DeepEqual(s.mem, msg.ms[s.ID]) {
					changed = true
					break
				}
			}
			m.loadLog += fmt.Sprintf(" (changed: %v)", changed)
			if changed {
				attachMem(m.all, msg.ms)
				m.previewd = ""
				m.refilter()
				return m, tea.Batch(m.rebuildEngine(), m.loadSemantic())
			}
		}
		return m, m.loadSemantic()
	case titleMsg:
		if msg.done {
			m.titling = 0
			if msg.err != nil {
				m.loadLog += "\ncsess: topic titles: " + msg.err.Error()
			}
			return m, nil
		}
		m.titling = max(0, m.titling-1)
		for i, tp := range msg.sess.topics {
			if topicKey(msg.sess, tp) == msg.key {
				msg.sess.topics[i].Title, msg.sess.topics[i].Named = msg.title, true
				m.previewd = ""
				m.syncPreview()
				break
			}
		}
		return m, waitTitle(m.titleCh)
	case semDebounceMsg:
		if msg.seq != m.semQuerySeq || m.sem == nil || !m.sem.asyncQuery || strings.TrimSpace(m.input.Value()) != msg.q {
			return m, nil
		}
		sem, seq, q := m.sem, msg.seq, msg.q
		return m, func() tea.Msg {
			return semQueryMsg{seq: seq, q: q, vec: sem.embedAsync(q)}
		}
	case semQueryMsg:
		if m.sem != nil && len(msg.vec) > 0 {
			m.sem.setQuery(msg.q, msg.vec)
			if msg.seq == m.semQuerySeq {
				m.refilter()
			}
		}
		return m, nil
	case semMsg:
		m.loadLog += fmt.Sprintf("\ncsess: embeddings   %6.1fms after start", float64(time.Since(m.loadStart).Microseconds())/1000)
		if msg.err != nil {
			m.note = "meaning search off: " + msg.err.Error()
		}
		for i, ts := range msg.topics {
			m.all[i].topics = ts
		}
		if msg.sem != nil {
			m.sem = msg.sem
		}
		m.previewd = ""
		m.refilter()
		return m, tea.Batch(m.startTitles(), m.scheduleSemQuery())
	case tea.WindowSizeMsg:
		m.w, m.h = msg.Width, msg.Height
		m.input.Width = max(10, m.w-30)
		m.layout()
		return m, nil
	case tea.KeyMsg:
		if m.renaming != nil {
			return m.updateRename(msg)
		}
		if m.sorting {
			return m.updateSort(msg)
		}
		if m.pickingAgent {
			return m.updateAgentPick(msg)
		}
		switch msg.String() {
		case "ctrl+s":
			m.sorting, m.sortPick = true, m.sortBy
			return m, nil
		case "ctrl+e":
			m.showPreview = !m.showPreview
			m.layout()
			return m, nil
		case "ctrl+g":
			m.pinsOff = !m.pinsOff
			m.cursor, m.offset = 0, 0
			m.refilter()
			m.syncPreview()
			return m, nil
		case "ctrl+t":
			if len(m.shown) > 0 {
				m.togglePin(m.shown[m.cursor].S)
			}
			return m, nil
		case "ctrl+r":
			if len(m.shown) > 0 {
				s := m.shown[m.cursor].S
				m.renaming = s
				m.rename = textinput.New()
				m.rename.Prompt = "rename ❯ "
				m.rename.PromptStyle = sSelTitle
				m.rename.CharLimit = 200
				m.rename.Width = max(10, m.w-30)
				m.rename.SetValue(s.Headline())
				m.rename.CursorEnd()
				m.input.Blur()
				return m, m.rename.Focus()
			}
			return m, nil
		case "ctrl+c":
			return m, tea.Quit
		case "esc":
			if !m.normalMode {
				m.normalMode = true
				m.input.Blur()
				return m, nil
			}
			if m.input.Value() != "" {
				m.input.SetValue("")
				m.refilter()
				return m, nil
			}
			return m, tea.Quit
		case "ctrl+o":
			if len(m.shown) == 0 {
				return m, nil
			}
			if m.shown[m.cursor].S.mem == nil {
				m.note = "no uteke summary for this session; enter resumes it"
				return m, nil
			}
			m.chosen, m.fresh = m.shown[m.cursor].S, true
			return m, tea.Quit
		case "enter":
			if len(m.shown) > 0 {
				m.pickingAgent = true
				m.agentPick = m.lastAgent
				if i := sessionAgent(m.shown[m.cursor].S); i >= 0 {
					m.agentPick = i
				}
				m.agentMark = m.agentPick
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
		if m.normalMode {
			switch msg.String() {
			case "j":
				m.move(1)
			case "k":
				m.move(-1)
			case "g":
				m.move(-len(m.shown))
			case "G":
				m.move(len(m.shown))
			case "i", "a", "/":
				m.normalMode = false
				return m, m.input.Focus()
			case "q":
				return m, tea.Quit
			}
			return m, nil
		}
	case tea.MouseMsg:
		if !m.previewVisible() {
			return m, nil
		}
		var cmd tea.Cmd
		m.vp, cmd = m.vp.Update(msg)
		return m, cmd
	}
	before := m.input.Value()
	var cmd tea.Cmd
	m.input, cmd = m.input.Update(msg)
	if m.input.Value() != before {
		m.note = ""
		m.cursor, m.offset = 0, 0
		m.refilter()
		if sc := m.scheduleSemQuery(); sc != nil {
			return m, tea.Batch(cmd, sc)
		}
	}
	return m, cmd
}

// updateSort drives the sort picker: move, enter applies, esc cancels.
func (m model) updateSort(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc", "ctrl+s", "q":
		m.sorting = false
	case "ctrl+c":
		return m, tea.Quit
	case "up", "ctrl+p", "ctrl+k", "k":
		m.sortPick = (m.sortPick - 1 + len(sortModes)) % len(sortModes)
	case "down", "ctrl+n", "ctrl+j", "j":
		m.sortPick = (m.sortPick + 1) % len(sortModes)
	case "enter":
		m.sorting, m.sortBy = false, m.sortPick
		m.cursor, m.offset = 0, 0
		m.refilter()
	default:
		if k := msg.String(); len(k) == 1 && k[0] >= '1' && int(k[0]-'1') < len(sortModes) {
			m.sorting, m.sortBy = false, int(k[0]-'1')
			m.cursor, m.offset = 0, 0
			m.refilter()
		}
	}
	return m, nil
}

// sortView is the sort picker box.
func (m model) sortView() string {
	lines := []string{sSelTitle.Render("Sort by"), ""}
	for i, sm := range sortModes {
		mark := "  "
		if i == m.sortBy {
			mark = "• "
		}
		line := fmt.Sprintf("%s%d  %s", mark, i+1, sm.name)
		if i == m.sortPick {
			lines = append(lines, sBar.Render("▌")+sSelTitle.Render(line))
		} else {
			lines = append(lines, " "+line)
		}
	}
	lines = append(lines, "", sMuted.Render("↑↓ move · enter/1-"+fmt.Sprint(len(sortModes))+" pick · esc cancel"))
	return lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(lipgloss.Color("8")).
		Padding(0, 2).Render(strings.Join(lines, "\n"))
}

func (m model) updateRename(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc", "ctrl+c":
		m.renaming = nil
		return m, m.input.Focus()
	case "enter":
		s, title := m.renaming, oneLine(m.rename.Value())
		m.renaming = nil
		if title != "" && !(s.Named && title == s.Title) {
			if err := renameSession(s.Path, s.ID, title); err != nil {
				m.note = "rename failed: " + err.Error()
			} else {
				s.Title, s.Named = title, true
				m.previewd = ""
				m.refilter()
				m.note = ""
				return m, tea.Batch(m.input.Focus(), m.rebuildEngine())
			}
		}
		return m, m.input.Focus()
	}
	var cmd tea.Cmd
	m.rename, cmd = m.rename.Update(msg)
	return m, cmd
}

func (m *model) togglePin(s *Session) {
	if _, ok := m.pins[s.ID]; ok {
		delete(m.pins, s.ID)
	} else {
		m.pins[s.ID] = time.Now()
	}
	if err := m.pins.Save(m.pinsPath); err != nil {
		m.note = "pin not saved: " + err.Error()
	}
	m.previewd = ""
	m.refilter()
	for i, x := range m.shown { // list reordered: follow the session
		if x.S == s {
			m.cursor = i
			break
		}
	}
	m.clampOffset()
	m.syncPreview()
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
	if m.normalMode {
		chip += " " + sSelTitle.Render("[NORMAL]")
	}
	count := sMuted.Render(fmt.Sprintf("%d/%d", len(m.shown), len(m.all)))
	status := ""
	switch {
	case m.engine == nil && m.input.Value() != "":
		status = "  " + sMuted.Render("indexing…")
	case m.titling > 0 && m.note == "":
		status = "  " + sMuted.Render(fmt.Sprintf("naming %d topics…", m.titling))
	case m.note != "":
		status = "  " + sErr.Render(m.note)
	case len(m.byMeaning) > 0:
		status = "  " + sSelTitle.Render(fmt.Sprintf("≈ %d by meaning", len(m.byMeaning))) + sMuted.Render(" ("+m.sem.label()+")")
	case m.sem != nil:
		status = "  " + sMuted.Render("≈ "+m.sem.label())
	}
	search := m.input.View()
	if m.renaming != nil {
		search = m.rename.View()
		status = "  " + sMuted.Render("enter save (also in claude's /resume) · esc cancel")
	}
	if m.sortBy > 0 {
		count += sMuted.Render(" ↕ " + sortModes[m.sortBy].short)
	}
	if m.pinsOff {
		count += sMuted.Render(" 📌off")
	}
	header := lipgloss.JoinHorizontal(lipgloss.Top, search, "  ", chip, " ", count, status)
	header = ansi.Truncate(header, m.w, "")

	lw := m.listWidth()
	var rows []string
	end := min(len(m.shown), m.offset+m.visibleRows())
	for i := m.offset; i < end; i++ {
		rows = append(rows, m.renderRow(m.shown[i], i == m.cursor, lw)...)
	}
	list := lipgloss.NewStyle().Width(lw).Height(m.bodyHeight()).MaxHeight(m.bodyHeight()).
		Render(strings.Join(rows, "\n"))
	body := list
	if m.previewVisible() {
		sep := sMuted.Render(strings.Repeat("│\n", m.bodyHeight()-1) + "│")
		body = lipgloss.JoinHorizontal(lipgloss.Top, list, " ", sep, " ", m.vp.View())
	}
	if m.sorting {
		body = lipgloss.Place(m.w, m.bodyHeight(), lipgloss.Center, lipgloss.Center, m.sortView())
	} else if m.pickingAgent {
		body = lipgloss.Place(m.w, m.bodyHeight(), lipgloss.Center, lipgloss.Center, m.agentView())
	}

	pv := "^e preview"
	if m.previewVisible() {
		pv = "^e hide preview · ^d/^u scroll it"
	}
	help := sMuted.Render("↑↓/^n^p move · type to search · tab profile · " + pv + " · enter resume · ^o new from summary · ^t pin · ^g pins on top · ^s sort · ^r rename · esc normal (j/k, i insert, q quit)")
	return header + "\n\n" + body + "\n" + ansi.Truncate(help, m.w, "…")
}

func (m model) renderRow(r Row, sel bool, w int) []string {
	s := r.S
	bar := "  "
	ts := sTitle
	if sel {
		bar = sBar.Render("▌ ")
		ts = sSelTitle
	}
	full := !m.previewVisible()
	text := r.Title()
	if tp := r.topic(); tp != nil && full {
		text += fmt.Sprintf(" (topic %d/%d)", r.Topic+1, len(s.topics))
	}
	// The account leads the row and keeps its width; the title gives way.
	lead := accountBadge(s.Profile, m.badgeWidth()) + " "
	if _, ok := m.pins[s.ID]; ok {
		lead += "📌 "
	}
	title := lead + ts.Render(ansi.Truncate(text, max(1, w-3-lipgloss.Width(lead)), "…"))
	mark := ""
	if s.mem != nil {
		mark = sSelTitle.Render("◆ ")
	}
	if full { // title, then meta and the match on one muted line
		meta := "  " + mark + sMuted.Render(shortAge(s.Updated)+" · "+dirLabel(s))
		meta = ansi.Truncate(meta, (w-3)/2, "…")
		line2 := meta
		if why := m.whyLine(r, w-3-lipgloss.Width(meta)-3); why != "" {
			line2 += "   " + why
		}
		return []string{bar + title, bar + line2, ""}
	}
	where := s.Where()
	if t := r.topic(); t != nil { // which session, and where in it
		where += fmt.Sprintf(" · topic %d/%d of %s", r.Topic+1, len(s.topics), s.Headline())
	}
	meta := mark + sMuted.Render(relTime(s.Updated)+" · "+where)
	return []string{
		bar + title,
		bar + m.whyLine(r, w-3),
		bar + ansi.Truncate(meta, w-3, "…"),
		"",
	}
}

// whyLine is the row's second line: with a query, where it matched (or that
// it matched by meaning); without one, the latest activity.
func (m model) whyLine(r Row, w int) string {
	s := r.S
	if h, ok := m.topHit(r); ok {
		label := sMuted.Render(h.Field + ": ")
		return label + snippet(h, w-lipgloss.Width(label), sHit, sMuted)
	}
	if m.byMeaning[r] {
		if t := m.engine.BestTurn(r); t > 0 && t <= len(s.Prompts) {
			label := sSelTitle.Render(fmt.Sprintf("≈ exchange %d: ", t))
			return label + sMuted.Render(ansi.Truncate(oneLine(s.Prompts[t-1]), w-lipgloss.Width(label), "…"))
		}
		label := sSelTitle.Render("≈ meaning")
		if a := s.Activity(); a != "" {
			return ansi.Truncate(label+sMuted.Render(" · "+a), w, "…")
		}
		return label
	}
	if a := s.Activity(); a != "" {
		return sMuted.Render(ansi.Truncate("↳ "+oneLine(a), w, "…"))
	}
	return ""
}

// rowHits are the query's hits in r: in its topic's exchanges (plus the
// session's title and notes), or anywhere for a whole-session row.
func (m model) rowHits(r Row) []Hit {
	hs := m.explain.Hits(r.S)
	t := r.topic()
	if t == nil {
		return hs
	}
	var out []Hit
	for _, h := range hs {
		if h.Turn == 0 || h.Turn-1 >= t.Start && h.Turn-1 < t.End {
			out = append(out, h)
		}
	}
	return out
}

// topHit is the hit to show first: the best one in the exchange that made
// the row rank, else its best.
func (m model) topHit(r Row) (Hit, bool) {
	hs := m.rowHits(r)
	if len(hs) == 0 {
		return Hit{}, false
	}
	if t := m.engine.BestTurn(r); t > 0 {
		for _, h := range hs {
			if h.Turn == t {
				return h, true
			}
		}
	}
	return hs[0], true
}

// matchedTurn is the exchange to show for the query: the one that ranked
// the row, else its first keyword hit in an exchange. 0 = none.
func (m model) matchedTurn(r Row) (turn int, byMeaning bool) {
	if t := m.engine.BestTurn(r); t > 0 && t <= len(r.S.Prompts) {
		return t, m.byMeaning[r]
	}
	for _, h := range m.rowHits(r) {
		if h.Turn > 0 {
			return h.Turn, false
		}
	}
	return 0, false
}

// renderTurn shows exchange t: the prompt, files and commands that match,
// and Claude's reply around the densest match.
func (m model) renderTurn(s *Session, t int, byMeaning bool, w int) string {
	wrap := lipgloss.NewStyle().Width(w)
	plain := lipgloss.NewStyle()
	var b strings.Builder
	how := "best keyword match"
	if byMeaning {
		how = "closest in meaning (" + m.sem.label() + ")"
	}
	b.WriteString("\n" + sHeading.Render(fmt.Sprintf("Exchange %d/%d", t, len(s.Prompts))) + sMuted.Render("  "+how) + "\n")
	p, _ := m.explain.Match(s.Prompts[t-1])
	b.WriteString(wrap.Render(sTitle.Render("you ")+excerpt(p, 500, sHit, plain)) + "\n")
	if t-1 < len(s.Tools) && s.Tools[t-1] != "" {
		var hs []Hit // matching lines, most query words first
		for _, line := range strings.Split(s.Tools[t-1], "\n") {
			if h, ok := m.explain.Match(line); ok {
				hs = append(hs, h)
			}
		}
		sort.SliceStable(hs, func(a, b int) bool { return hs[a].Words() > hs[b].Words() })
		for _, h := range hs[:min(len(hs), 4)] {
			b.WriteString(wrap.Render(sMuted.Render("ran  ")+excerpt(h, 200, sHit, sMuted)) + "\n")
		}
		if len(hs) > 4 {
			b.WriteString(sMuted.Render(fmt.Sprintf("     +%d more matching commands/files", len(hs)-4)) + "\n")
		}
	}
	if t-1 < len(s.Replies) && s.Replies[t-1] != "" {
		r, _ := m.explain.Match(s.Replies[t-1])
		b.WriteString(wrap.Render(sTitle.Render("claude ")+excerpt(r, 900, sHit, plain)) + "\n")
	}
	return b.String()
}

func (m model) renderPreview(r Row, w int) string {
	s := r.S
	wrap := lipgloss.NewStyle().Width(w)
	var b strings.Builder
	b.WriteString(wrap.Render(sSelTitle.Render(r.Title())) + "\n")
	tp := r.topic()
	if tp != nil {
		b.WriteString(wrap.Render(sMuted.Render(fmt.Sprintf("topic %d/%d · exchanges %d–%d of ", r.Topic+1, len(s.topics), tp.Start+1, tp.End))+s.Headline()) + "\n")
	} else if s.Headline() != s.Title {
		b.WriteString(wrap.Render(sMuted.Render("started as: ")+s.Title) + "\n")
	}
	if a := s.Activity(); a != "" && tp == nil {
		b.WriteString(wrap.Render(sMuted.Render("latest:     ")+clip(oneLine(a), 200)) + "\n")
	}
	pin := ""
	if t, ok := m.pins[s.ID]; ok {
		pin = sSelTitle.Render("📌 pinned ") + sMuted.Render(relTime(t)+" · ")
	}
	b.WriteString(pin + accountBadge(s.Profile, 0) + sMuted.Render(" · "+s.ID) + "\n")
	kv := func(k, v string) {
		if v != "" {
			b.WriteString(wrap.Render(sMuted.Render(k+" ")+v) + "\n")
		}
	}
	kv("dir    ", shortPath(s.CWD))
	if s.Moved() {
		kv("now in ", shortPath(s.LastCWD))
	}
	kv("branch ", s.Branch)
	kv("started", s.Started.Local().Format("2006-01-02 15:04"))
	kv("updated", s.Updated.Local().Format("2006-01-02 15:04")+"  ("+relTime(s.Updated)+")")
	kv("prompts", fmt.Sprint(len(s.Prompts)))

	if hs := m.rowHits(r); len(hs) > 0 {
		got, total := m.explain.Terms(hs)
		b.WriteString("\n" + sHeading.Render("Why it matched") + sMuted.Render(fmt.Sprintf("  %d/%d words · %d places", got, total, len(hs))) + "\n")
		for _, h := range hs[:min(len(hs), 8)] {
			label := sMuted.Render(fmt.Sprintf("%-13s ", h.Field))
			b.WriteString(label + snippet(h, max(10, w-lipgloss.Width(label)), sHit, lipgloss.NewStyle()) + "\n")
		}
	} else if m.byMeaning[r] {
		b.WriteString("\n" + sHeading.Render("Why it matched") + sMuted.Render("  no shared words: close in meaning to the query ("+m.sem.label()+")") + "\n")
	}
	if t, mean := m.matchedTurn(r); t > 0 {
		b.WriteString(m.renderTurn(s, t, mean, w))
	}

	if len(s.topics) > 1 {
		b.WriteString("\n" + sHeading.Render("Topics") + sMuted.Render(fmt.Sprintf("  %d in this session", len(s.topics))) + "\n")
		for i, t := range s.topics {
			mark, st := "  ", lipgloss.NewStyle()
			if i == r.Topic {
				mark, st = sBar.Render("▶ "), sSelTitle
			}
			rng := sMuted.Render(fmt.Sprintf("%3d–%-3d ", t.Start+1, t.End))
			b.WriteString(ansi.Truncate(mark+rng+st.Render(t.Title), w, "…") + "\n")
		}
	}

	if s.mem != nil {
		l := s.mem.Latest()
		b.WriteString("\n" + sHeading.Render("uteke") + sMuted.Render(fmt.Sprintf("  %d summaries · %d observations · ^o new session from this", len(s.mem.Summaries), len(s.mem.Obs))) + "\n")
		sec := func(k, v string) {
			if v != "" {
				b.WriteString(wrap.Render(sTitle.Render(k)+" "+clip(oneLine(v), 600)) + "\n")
			}
		}
		sec("Request:", l.Request)
		sec("Completed:", l.Completed)
		sec("Learned:", l.Learned)
		sec("Next:", l.NextSteps)
		if n := len(s.mem.Obs); n > 0 {
			for _, o := range s.mem.Obs[max(0, n-12):] {
				b.WriteString(wrap.Render(sMuted.Render("• ["+o.Type+"] ")+clip(o.Title, 160)) + "\n")
			}
		}
	}

	from, to := 0, len(s.Prompts)
	head := "Prompts"
	if tp != nil {
		from, to = tp.Start, tp.End
		head = fmt.Sprintf("Prompts in this topic (%d–%d)", from+1, to)
	}
	b.WriteString("\n" + sHeading.Render(head) + "\n")
	for i := from; i < to; i++ {
		line := fmt.Sprintf("%2d. %s", i+1, clip(oneLine(s.Prompts[i]), 280))
		b.WriteString(wrap.Render(line) + "\n")
	}
	if s.LastReply != "" && tp == nil {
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

// Moved reports whether the session's cwd changed since it started.
func (s *Session) Moved() bool { return s.LastCWD != "" && s.LastCWD != s.CWD }

// Where is the row's folder: the start dir, plus where it is now if it
// moved ("~/a → b" for a subfolder of the start dir, else "~/a → ~/c").
func (s *Session) Where() string {
	w := shortPath(s.CWD)
	if !s.Moved() {
		return w
	}
	if rel, err := filepath.Rel(s.CWD, s.LastCWD); err == nil && !strings.HasPrefix(rel, "..") {
		return w + " → " + rel
	}
	return w + " → " + shortPath(s.LastCWD)
}

func shortPath(p string) string {
	if home != "" && strings.HasPrefix(p, home) {
		return "~" + p[len(home):]
	}
	return p
}

// shortAge is relTime for the aligned list column: now, 7m, 2h, 3d, Jan 2.
func shortAge(t time.Time) string {
	return strings.TrimSuffix(strings.Replace(relTime(t), "just now", "now", 1), " ago")
}

// dirLabel is the session's folder for the list column: the last path
// element (where it ended up, if it moved), "tmp" for temp dirs.
func dirLabel(s *Session) string {
	d := s.CWD
	if s.Moved() {
		d = s.LastCWD
	}
	if strings.HasPrefix(d, "/private/var/folders/") || strings.HasPrefix(d, "/var/folders/") || strings.HasPrefix(d, os.TempDir()) || strings.HasPrefix(d, "/tmp/") {
		return "tmp"
	}
	if d == home {
		return "~"
	}
	return filepath.Base(d)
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
	return resumeWith(s.Profile, s.ID, s.ProfileDir)
}

// resumeWith builds the resume command for a profile from the shared registry.
// Claude sessions get CLAUDE_CONFIG_DIR; agy/opencode strip it and use the
// agent's own resume template.
func resumeWith(profile, id, profileDir string) (string, []string, []string) {
	spec, ok := agentForProfile(profile)
	if !ok {
		spec = agentSpec{Kind: "claude", Resume: []string{"claude", "--resume", "{id}"}, ConfigDir: profileDir}
	}
	if len(spec.Resume) == 0 {
		spec.Resume = []string{"claude", "--resume", "{id}"}
	}
	return resolveBin(spec.Resume[0]), fillTemplate(spec.Resume, id, ""), agentEnv(spec)
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// sessionCmd is resumeCmd, or with fresh a new claude in the same profile and
// dir whose first prompt is s's claude-mem summary (see freshPrompt).
func sessionCmd(s *Session, fresh bool) (string, []string, []string) {
	bin, argv, env := resumeCmd(s)
	if fresh && s.mem != nil {
		argv = []string{"claude", freshPrompt(s)}
	}
	return bin, argv, env
}

// newTracer returns a func printing time since the last call, when
// CSESS_TRACE is set (CSESS_TRACE=exit also quits before the TUI).
func newTracer() func(string) {
	if os.Getenv("CSESS_TRACE") == "" {
		return func(string) {}
	}
	t0 := time.Now()
	last := t0
	return func(phase string) {
		now := time.Now()
		fmt.Fprintf(os.Stderr, "csess: %-11s %6.1fms  (total %.1fms)\n", phase, float64(now.Sub(last).Microseconds())/1000, float64(now.Sub(t0).Microseconds())/1000)
		last = now
	}
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func main() {
	days := flag.Int("days", 14, "list sessions active in the last N days while the search is empty (0 = all); a search always covers all history")
	profSpec := flag.String("profiles", defaultProfilesSpec(), "comma list of profiles from ~/.config/agents.json (or name=dir)")
	showAll := flag.Bool("all", false, "include hidden projects (claude-mem observer sessions)")
	printOnly := flag.Bool("print", false, "print the resume command instead of running it")
	openMode := flag.String("open", envOr("CSESS_OPEN", openHere), "where to resume: here (exec in this terminal), kitty-window, kitty-tab, or a sh command run with $CSESS_CMD etc. (env CSESS_OPEN)")
	useTmux := flag.Bool("tmux", os.Getenv("CSESS_TMUX") != "0", "resume inside a new tmux session (survives the terminal quitting); a session that is already running is focused instead either way (env CSESS_TMUX=0 disables)")
	semOn := flag.Bool("semantic", true, "also match by meaning with embeddings (Gemini API when -gemini is on, else local)")
	geminiOn := flag.Bool("gemini", os.Getenv("CSESS_GEMINI") != "0", "use Gemini API (gemini-embedding-001) for -semantic search, falling back to embedd/local (env CSESS_GEMINI=0 disables; key from GEMINI_API_KEY or 1Password)")
	embeddSock := flag.String("embedd", defaultEmbeddSock(), "embedd service socket for -semantic (env EMBEDD_SOCK; \"\" = don't use it)")
	modelDir := flag.String("model", defaultModelDir(), "Model2Vec model dir, used in-process when embedd isn't running (env CSESS_MODEL; mailsync's is reused when installed)")
	indexOnly := flag.Bool("index", false, "embed every session into the vector cache (all days unless -days is given), print a summary, then exit; e.g. after editing the embedd vocab")
	fetchModel := flag.Bool("fetch-model", false, "download the embedding model (~530 MB, pinned, SHA-256 checked) into "+shortPath(ownModelDir())+", then exit")
	llmConfig := flag.String("llm-config", defaultLLMConfig(), "YAML whose summary: block lists the local model endpoints that name topics (mailsync's config; env CSESS_LLM_CONFIG; \"\" = first-prompt titles only)")
	utekeCfg := defaultUtekeConfig()
	utekeURL := flag.String("uteke", utekeCfg.BaseURL, "uteke base URL to read summaries/observations from (\"\" = off; env CSESS_UTEKE_URL)")
	noCache := flag.Bool("no-cache", false, "ignore and don't write the index at "+shortPath(defaultIndexPath()))
	flag.Usage = func() {
		o := flag.CommandLine.Output()
		fmt.Fprintln(o, "usage: csess [flags]                 search and resume sessions (TUI)")
		fmt.Fprintln(o, "       csess pin [-title T] SESSION_ID   pin (and optionally rename) a session")
		fmt.Fprintln(o, "       csess unpin SESSION_ID")
		fmt.Fprintln(o, "       csess rename SESSION_ID TITLE...  same as claude's /rename")
		fmt.Fprintln(o, "       csess pins                        list pinned sessions")
		fmt.Fprintln(o, "\nflags:")
		flag.PrintDefaults()
	}
	if ok, err := runSubcommand(os.Args[1:], os.Stdout); ok {
		if err != nil {
			fmt.Fprintln(os.Stderr, "csess:", err)
			os.Exit(1)
		}
		return
	}
	flag.Parse()
	trace := newTracer()

	if *fetchModel {
		if err := fetchModelCmd(ownModelDir()); err != nil {
			fmt.Fprintln(os.Stderr, "csess:", err)
			os.Exit(1)
		}
		return
	}
	profiles, err := parseProfiles(*profSpec)
	if err != nil {
		fmt.Fprintln(os.Stderr, "csess:", err)
		os.Exit(2)
	}
	var ix *Index
	if !*noCache {
		ix = LoadIndex(defaultIndexPath())
	}
	if *indexOnly {
		daysSet := false
		flag.Visit(func(f *flag.Flag) { daysSet = daysSet || f.Name == "days" })
		if !daysSet {
			*days = 0
		}
		if !*semOn || *noCache {
			fmt.Fprintln(os.Stderr, "csess: -index needs -semantic and the cache")
			os.Exit(2)
		}
	}
	pinsPath := defaultPinsPath()
	pins := LoadPins(pinsPath)
	opt := ScanOptions{IncludeHidden: *showAll, HiddenProjects: []string{"claude-mem-observer-sessions"}, Index: ix, Keep: pins}
	var since time.Time // the empty-search list's window; searches see everything
	if *days > 0 {
		since = time.Now().Add(-time.Duration(*days) * 24 * time.Hour)
	}
	if *indexOnly && *days > 0 {
		opt.Since = since
	}
	trace("load index")
	sessions := Scan(profiles, opt)
	trace("scan")
	if err := ix.Save(); err != nil {
		fmt.Fprintln(os.Stderr, "csess: save index:", err)
	}
	trace("save index")
	if len(sessions) == 0 {
		fmt.Fprintln(os.Stderr, "csess: no sessions found")
		os.Exit(1)
	}
	vecPath, memCache := defaultVecPath(), defaultMemCachePath()
	if *noCache {
		vecPath, memCache = "", ""
	}
	geminiKey := ""
	if *semOn && *geminiOn {
		geminiKey = resolveGeminiKey(envOr("CSESS_GEMINI_OP", defaultGeminiOPRef))
	}
	loadSem := func(ss []*Session) (*Semantic, error) {
		return LoadSemanticGemini(geminiKey, *embeddSock, *modelDir, vecPath, ss)
	}
	if !*semOn {
		loadSem = nil
	}

	if *utekeURL == "" {
		utekeCfg.BaseURL = ""
	} else {
		utekeCfg.BaseURL = normalizeUtekeURL(*utekeURL)
	}
	if *indexOnly {
		if utekeCfg.BaseURL != "" {
			if ms, err := ReadUteke(utekeCfg, sessions); err != nil {
				fmt.Fprintln(os.Stderr, "csess: uteke (ignored):", err)
			} else if ms != nil {
				attachMem(sessions, ms)
			}
		}
		sem, err := loadSem(sessions)
		if err != nil {
			fmt.Fprintln(os.Stderr, "csess: embedding model:", err)
		}
		if sem == nil {
			fmt.Fprintln(os.Stderr, "csess: no embedder (embedd not running and no model; see -fetch-model)")
			os.Exit(1)
		}
		defer sem.Close()
		n := 0
		for _, vs := range sem.vecs {
			n += len(vs)
		}
		fmt.Printf("csess: %d sessions, %d texts (summaries + exchanges), %d embedded now · %s (%s)\n",
			len(sessions), n, sem.fresh, sem.label(), sem.backend)
		return
	}

	// The TUI starts from caches; the claude-mem db (slow when cold) and the
	// embeddings load behind it, see model.Init.
	if utekeCfg.BaseURL != "" && memCache != "" {
		attachMem(sessions, loadMemCache(memCache))
	}
	trace("mem cache")
	mdl := newModel(sessions, profiles, nil, nil)
	snap := snapshot(sessions)
	mdl.initEngine = func() tea.Msg { return engineMsg{buildEngine(sessions, snap), 0} }
	mdl.utekeCfg, mdl.memCache, mdl.loadSem = utekeCfg, memCache, loadSem
	mdl.pins, mdl.pinsPath, mdl.since = pins, pinsPath, since
	mdl.lastAgentPath = defaultLastAgentPath()
	mdl.lastAgent = loadLastAgent(mdl.lastAgentPath)
	if *llmConfig != "" && !*noCache {
		if ends := loadLLMEndpoints(*llmConfig); len(ends) > 0 {
			mdl.titler = newTitler(ends, defaultTitleCachePath())
		}
	}
	mdl.refilter() // pinned first

	trace("engine")
	if os.Getenv("CSESS_TRACE") == "exit" {
		return
	}
	res, err := tea.NewProgram(mdl, tea.WithAltScreen(), tea.WithMouseCellMotion(), tea.WithOutput(os.Stderr)).Run()
	if err != nil {
		fmt.Fprintln(os.Stderr, "csess:", err)
		os.Exit(1)
	}
	res.(model).sem.Close()
	if os.Getenv("CSESS_TRACE") != "" {
		fmt.Fprintln(os.Stderr, res.(model).loadLog)
	}
	s, fresh, agent := res.(model).chosen, res.(model).fresh, res.(model).chosenAgent
	if s == nil {
		return
	}
	if *printOnly {
		bin, argv, env := sessionCmdForAgent(s, fresh, agent)
		fmt.Println(shellLine(s, bin, argv, env))
		return
	}
	if err := openSessionWithAgent(*openMode, *useTmux, s, fresh, agent); err != nil {
		fmt.Fprintln(os.Stderr, "csess:", err)
		os.Exit(1)
	}
}

// sortMode is one order of the list (ctrl+s). Mode 0 is relevance: the
// search ranking, or the newest first with an empty search.
type sortMode struct {
	name, short string
	less        func(a, b Row) bool // nil: keep the ranking
}

var sortModes = []sortMode{
	{"relevance (best match; newest when not searching)", "relevance", nil},
	{"last active, newest first", "newest", func(a, b Row) bool { return a.S.Updated.After(b.S.Updated) }},
	{"last active, oldest first", "oldest", func(a, b Row) bool { return a.S.Updated.Before(b.S.Updated) }},
	{"started, newest first", "started", func(a, b Row) bool { return started(a.S).After(started(b.S)) }},
	{"name, A–Z", "name", func(a, b Row) bool { return strings.ToLower(a.Title()) < strings.ToLower(b.Title()) }},
	{"folder, A–Z (newest first within)", "folder", func(a, b Row) bool {
		if a.S.CWD != b.S.CWD {
			return strings.ToLower(shortPath(a.S.CWD)) < strings.ToLower(shortPath(b.S.CWD))
		}
		return a.S.Updated.After(b.S.Updated)
	}},
	{"most prompts first", "longest", func(a, b Row) bool { return len(a.S.Prompts) > len(b.S.Prompts) }},
}

func (sm sortMode) sort(rs []Row) {
	if sm.less != nil {
		sort.SliceStable(rs, func(i, j int) bool { return sm.less(rs[i], rs[j]) })
	}
}

func started(s *Session) time.Time {
	if s.Started.IsZero() {
		return s.Updated
	}
	return s.Started
}

type semDebounceMsg struct {
	seq int
	q   string
}

type semQueryMsg struct {
	seq int
	q   string
	vec []float32
}

func (m *model) scheduleSemQuery() tea.Cmd {
	if m.sem == nil || !m.sem.asyncQuery {
		return nil
	}
	q := strings.TrimSpace(m.input.Value())
	if q == "" || m.sem.hasQuery(q) {
		return nil
	}
	m.semQuerySeq++
	seq := m.semQuerySeq
	return tea.Tick(220*time.Millisecond, func(time.Time) tea.Msg {
		return semDebounceMsg{seq: seq, q: q}
	})
}
