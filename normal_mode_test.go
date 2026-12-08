package main

import (
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

func TestNormalModeJK(t *testing.T) {
	ss := []*Session{
		{ID: "1", Title: "first"},
		{ID: "2", Title: "second"},
		{ID: "3", Title: "third"},
	}
	m := newModel(ss, []Profile{{Name: "work"}}, nil, nil)
	m.input.SetValue("sec")

	// Esc enters normal mode without clearing query
	nm, _ := m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = nm.(model)
	if !m.normalMode {
		t.Fatalf("expected normalMode=true after esc")
	}
	if m.input.Value() != "sec" {
		t.Fatalf("query should stay intact on first esc, got %q", m.input.Value())
	}

	// j moves cursor down, does not modify input
	nm, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'j'}})
	m = nm.(model)
	if m.cursor != 1 || m.input.Value() != "sec" {
		t.Fatalf("after j: cursor=%d input=%q", m.cursor, m.input.Value())
	}

	// k moves cursor back up
	nm, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'k'}})
	m = nm.(model)
	if m.cursor != 0 {
		t.Fatalf("after k: cursor=%d, want 0", m.cursor)
	}

	// i exits normal mode
	nm, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'i'}})
	m = nm.(model)
	if m.normalMode {
		t.Fatalf("expected normalMode=false after i")
	}
}
