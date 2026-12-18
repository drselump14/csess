package main

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

func TestPreviewToggle(t *testing.T) {
	ss := []*Session{{ID: "1", Title: "first"}, {ID: "2", Title: "second"}}
	m := newModel(ss, []Profile{{Name: "work"}}, nil, nil)
	nm, _ := m.Update(tea.WindowSizeMsg{Width: 140, Height: 30})
	m = nm.(model)

	if !m.previewVisible() || m.listWidth() != 56 || m.vp.Width != 140-56-3 {
		t.Fatalf("preview should start shown: visible=%v list=%d vp=%d", m.previewVisible(), m.listWidth(), m.vp.Width)
	}

	nm, _ = m.Update(tea.KeyMsg{Type: tea.KeyCtrlE})
	m = nm.(model)
	if m.previewVisible() || m.listWidth() != 140 {
		t.Fatalf("ctrl+e should hide the preview, got visible=%v width=%d", m.previewVisible(), m.listWidth())
	}
	if strings.Contains(m.View(), "│") {
		t.Fatalf("hidden preview should draw no separator")
	}
	nm, _ = m.Update(tea.KeyMsg{Type: tea.KeyCtrlE})
	m = nm.(model)

	// too narrow: the toggle stays on but the pane is not drawn
	nm, _ = m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m = nm.(model)
	if m.previewVisible() || m.listWidth() != 100 {
		t.Fatalf("below %d columns the preview should hide", minPreviewWidth)
	}
}
