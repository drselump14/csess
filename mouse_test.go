package main

import (
	"fmt"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

func mouseModel(t *testing.T, w, h int) model {
	t.Helper()
	var ss []*Session
	for i := range 40 {
		ss = append(ss, &Session{ID: fmt.Sprint(i), Title: fmt.Sprintf("session-%02d", i)})
	}
	nm, _ := newModel(ss, []Profile{{Name: "work"}}, nil, nil).Update(tea.WindowSizeMsg{Width: w, Height: h})
	return nm.(model)
}

// find returns where text is drawn, so the tests click what a user would see.
func find(t *testing.T, m model, text string) (x, y int) {
	t.Helper()
	for y, line := range strings.Split(ansi.Strip(m.View()), "\n") {
		if before, _, ok := strings.Cut(line, text); ok {
			return ansi.StringWidth(before), y
		}
	}
	t.Fatalf("%q is not on screen:\n%s", text, ansi.Strip(m.View()))
	return 0, 0
}

func mouse(m model, x, y int, b tea.MouseButton, a tea.MouseAction) (model, tea.Cmd) {
	nm, cmd := m.Update(tea.MouseMsg{X: x, Y: y, Button: b, Action: a})
	return nm.(model), cmd
}

func click(m model, x, y int) (model, tea.Cmd) {
	m, _ = mouse(m, x, y, tea.MouseButtonLeft, tea.MouseActionPress)
	return mouse(m, x, y, tea.MouseButtonLeft, tea.MouseActionRelease)
}

func settle(m model) model {
	m.mouse.openedAt = time.Now().Add(-time.Second)
	return m
}

func TestClickOpensSession(t *testing.T) {
	for _, h := range []int{20, 60} { // cramped and roomy pickers
		m := mouseModel(t, 72, h)
		title := m.shown[3].S.Title
		x, y := find(t, m, title)
		m, _ = click(m, x, y+1) // the row's second line counts too
		if !m.pickingAgent || m.shown[m.cursor].S.Title != title {
			t.Fatalf("h=%d: click should open the picker for %s, cursor=%d", h, title, m.cursor)
		}
		last := len(agentChoices) - 1
		x, y = find(t, m, agentChoices[last].name)
		if early, _ := click(m, x, y); early.chosen != nil {
			t.Fatalf("h=%d: the second half of a double click must not choose an agent", h)
		}
		m, cmd := click(settle(m), x, y)
		if m.chosen == nil || m.chosen.Title != title || m.chosenAgent != agentChoices[last].id || cmd == nil {
			t.Fatalf("h=%d: chosen=%v agent=%q", h, m.chosen, m.chosenAgent)
		}
	}
}

func TestClickOutsidePickerCancels(t *testing.T) {
	m := mouseModel(t, 72, 40)
	x, y := find(t, m, m.shown[0].S.Title)
	m, _ = click(m, x, y)
	m, _ = click(settle(m), 0, 2)
	if m.pickingAgent || m.chosen != nil {
		t.Fatalf("click outside should only close the picker")
	}
}

func TestClickWithPreviewSelectsFirst(t *testing.T) {
	m := mouseModel(t, 140, 40)
	x, y := find(t, m, m.shown[2].S.Title)
	m, _ = click(m, x, y)
	if m.pickingAgent || m.cursor != 2 {
		t.Fatalf("first click should select: picking=%v cursor=%d", m.pickingAgent, m.cursor)
	}
	if m, _ = click(m, x, y); !m.pickingAgent {
		t.Fatalf("click on the selected session should open it")
	}
}

func TestClickSortOption(t *testing.T) {
	m := mouseModel(t, 72, 50)
	nm, _ := m.Update(tea.KeyMsg{Type: tea.KeyCtrlS})
	m = nm.(model)
	x, y := find(t, m, sortModes[2].name)
	if m, _ = click(m, x, y); m.sorting || m.sortBy != 2 {
		t.Fatalf("sorting=%v sortBy=%d", m.sorting, m.sortBy)
	}
}

func TestDragIsNotAClick(t *testing.T) {
	m := mouseModel(t, 72, 40)
	m, _ = mouse(m, 5, 5, tea.MouseButtonLeft, tea.MouseActionPress)
	if m, _ = mouse(m, 5, 11, tea.MouseButtonLeft, tea.MouseActionRelease); m.pickingAgent {
		t.Fatalf("a drag should not open a session")
	}
}

func TestWheelScrollsList(t *testing.T) {
	m := mouseModel(t, 72, 30)
	for range 2 * m.rowLines() {
		m, _ = mouse(m, 5, 5, tea.MouseButtonWheelDown, tea.MouseActionPress)
	}
	if m.offset != 2 || m.cursor != 2 {
		t.Fatalf("offset=%d cursor=%d, want 2 and 2", m.offset, m.cursor)
	}
	for range 500 {
		m, _ = mouse(m, 5, 5, tea.MouseButtonWheelDown, tea.MouseActionPress)
	}
	if want := len(m.shown) - m.visibleRows(); m.offset != want {
		t.Fatalf("offset=%d, want %d at the end", m.offset, want)
	}
}
