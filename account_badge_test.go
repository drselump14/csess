package main

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

func TestAccountBadgeNeverCut(t *testing.T) {
	const account = "a-long-account-name"
	ss := []*Session{{ID: "1", Profile: account, Title: strings.Repeat("long title ", 30)}}
	m := newModel(ss, []Profile{{Name: "work"}, {Name: account}}, nil, nil)
	for _, w := range []int{60, 110, 200} {
		nm, _ := m.Update(tea.WindowSizeMsg{Width: w, Height: 30})
		m = nm.(model)
		line := m.renderRow(Row{S: ss[0], Topic: -1}, false, m.listWidth())[0]
		if !strings.Contains(line, account) {
			t.Errorf("width %d: account cut: %q", w, line)
		}
		if lipgloss.Width(line) > m.listWidth() {
			t.Errorf("width %d: row is %d wide, list is %d", w, lipgloss.Width(line), m.listWidth())
		}
	}
	if a, b := lipgloss.Width(accountBadge("work", m.badgeWidth())), lipgloss.Width(accountBadge(account, m.badgeWidth())); a != b {
		t.Errorf("badges should align: %d vs %d", a, b)
	}
}
