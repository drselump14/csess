package main

import (
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

// headerLines is what View draws above the body: the search line and a gap.
const headerLines = 2

// doubleClick is how long a freshly opened picker ignores clicks, so that a
// double click on a row can't also choose whatever appears under the pointer.
const doubleClick = 400 * time.Millisecond

type mouseState struct {
	down     bool
	x, y     int // where the button went down
	wheel    int // wheel lines not yet worth a whole row
	openedAt time.Time
}

func (m model) updateMouse(msg tea.MouseMsg) (tea.Model, tea.Cmd) {
	if m.renaming != nil {
		return m, nil
	}
	if tea.MouseEvent(msg).IsWheel() {
		return m.updateWheel(msg)
	}
	switch msg.Action {
	case tea.MouseActionPress:
		m.mouse.down = msg.Button == tea.MouseButtonLeft
		m.mouse.x, m.mouse.y = msg.X, msg.Y
	case tea.MouseActionRelease:
		// Act on release: csess may exit on it, and a release arriving later
		// would be typed into the program that takes over the terminal.
		clicked := m.mouse.down && msg.X == m.mouse.x && msg.Y == m.mouse.y
		m.mouse.down = false
		if clicked {
			return m.click(msg.X, msg.Y)
		}
	}
	return m, nil
}

func (m model) click(x, y int) (tea.Model, tea.Cmd) {
	if m.sorting || m.pickingAgent {
		if time.Since(m.mouse.openedAt) < doubleClick {
			return m, nil
		}
		n, view := len(sortModes), m.sortView
		if m.pickingAgent {
			n, view = len(agentChoices), m.agentView
		}
		i, inside := m.pickerHit(view(), n, x, y)
		switch {
		case !inside:
			m.sorting, m.pickingAgent = false, false
		case i >= 0 && m.pickingAgent:
			return m.confirmAgent(i)
		case i >= 0:
			m.applySort(i)
		}
		return m, nil
	}
	i, ok := m.rowAt(x, y)
	if !ok {
		return m, nil
	}
	// With the preview, the first click shows the session and the next opens it.
	open := !m.previewVisible() || i == m.cursor
	m.move(i - m.cursor)
	if open {
		m.openAgentPicker()
	}
	return m, nil
}

// updateWheel scrolls the preview when the pointer is over it, the list otherwise.
func (m model) updateWheel(msg tea.MouseMsg) (tea.Model, tea.Cmd) {
	if m.sorting || m.pickingAgent {
		return m, nil
	}
	if m.previewVisible() && msg.X >= m.listWidth() {
		var cmd tea.Cmd
		m.vp, cmd = m.vp.Update(msg)
		return m, cmd
	}
	switch msg.Button {
	case tea.MouseButtonWheelUp:
		m.mouse.wheel--
	case tea.MouseButtonWheelDown:
		m.mouse.wheel++
	}
	if d := m.mouse.wheel / m.rowLines(); d != 0 {
		m.mouse.wheel -= d * m.rowLines()
		m.scrollList(d)
	}
	return m, nil
}

// scrollList moves the list by d rows, taking the cursor along only when it
// would leave the screen.
func (m *model) scrollList(d int) {
	if len(m.shown) == 0 {
		return
	}
	v := m.visibleRows()
	m.offset = min(max(0, m.offset+d), max(0, len(m.shown)-v))
	m.cursor = min(max(m.cursor, m.offset), m.offset+v-1, len(m.shown)-1)
	m.syncPreview()
}

func (m model) rowAt(x, y int) (int, bool) {
	line := y - headerLines
	if line < 0 || line >= m.bodyHeight() || x >= m.listWidth() {
		return 0, false
	}
	row := line / m.rowLines()
	i := m.offset + row
	return i, row < m.visibleRows() && i < len(m.shown)
}

// pickerPad is the blank lines around each picker option: narrow terminals
// (a phone) get taller options when there is room, as single lines are hard to tap.
func (m model) pickerPad(n int) int {
	if m.w < minPreviewWidth && 3*n+6 <= m.bodyHeight() {
		return 1
	}
	return 0
}

// pickerBox draws a picker: title, options, help.
func (m model) pickerBox(title string, options []string, marked, picked int, help string) string {
	pad := make([]string, m.pickerPad(len(options)))
	lines := []string{sSelTitle.Render(title), ""}
	for i, o := range options {
		mark := "  "
		if i == marked {
			mark = "• "
		}
		line := " " + mark + o
		if i == picked {
			line = sBar.Render("▌") + sSelTitle.Render(mark+o)
		}
		lines = append(lines, pad...)
		lines = append(lines, line)
		lines = append(lines, pad...)
	}
	lines = append(lines, "", sMuted.Render(help))
	return lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(lipgloss.Color("8")).
		Padding(0, 2).Render(strings.Join(lines, "\n"))
}

func (m model) placePicker(box string) string {
	return lipgloss.Place(m.w, m.bodyHeight(), lipgloss.Center, lipgloss.Center, box)
}

// pickerHit says which of a picker's n options is at (x, y), -1 for none, and
// whether the point is inside the box at all.
func (m model) pickerHit(box string, n, x, y int) (option int, inside bool) {
	for top, line := range strings.Split(m.placePicker(box), "\n") {
		before, _, found := strings.Cut(line, "╭")
		if !found {
			continue
		}
		left, line := lipgloss.Width(before), y-headerLines-top
		if x < left || x >= left+lipgloss.Width(box) || line < 0 || line >= lipgloss.Height(box) {
			return -1, false
		}
		line -= 3 // border, title, gap
		if i := line / (1 + 2*m.pickerPad(n)); line >= 0 && i < n {
			return i, true
		}
		return -1, true
	}
	return -1, false
}
