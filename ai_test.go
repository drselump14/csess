package main

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

func TestParseAIRanking(t *testing.T) {
	cases := []struct {
		out  string
		n    int
		want []int
		err  bool
	}{
		{"[3, 1, 2]", 5, []int{3, 1, 2}, false},
		{"```json\n[4,0]\n```", 5, []int{4, 0}, false},
		{"Here: [2, 2, 9, -1, 1]", 5, []int{2, 1}, false},
		{"[1, \"3\", 0]", 5, []int{1, 3, 0}, false}, // non-int JSON falls back to regex
		{"[]", 5, nil, false},
		{"", 5, nil, true},
		{"sorry, no idea", 5, nil, true},
	}
	for _, c := range cases {
		got, err := parseAIRanking(c.out, c.n)
		if (err != nil) != c.err {
			t.Errorf("parseAIRanking(%q) err = %v, want err %v", c.out, err, c.err)
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("parseAIRanking(%q) = %v, want %v", c.out, got, c.want)
		}
	}
}

func TestBuildAIPrompt(t *testing.T) {
	ss := []*Session{
		{Title: "Session search TUI", Profile: "work", CWD: "/tmp/a", Branch: "main", Updated: time.Now(),
			Prompts: []string{"build a tui", strings.Repeat("x", 1000)}},
		{Title: "Fix login", Profile: "personal", CWD: "/tmp/b", Updated: time.Now(), Prompts: []string{"oauth broken"}},
	}
	p, n := buildAIPrompt("where did I build the tui", ss)
	if n != 2 {
		t.Errorf("n = %d", n)
	}
	for _, want := range []string{"[0] Session search TUI | work | /tmp/a | main", "[1] Fix login | personal", "  - build a tui", "  - oauth broken", "QUERY: where did I build the tui"} {
		if !strings.Contains(p, want) {
			t.Errorf("prompt missing %q", want)
		}
	}
	if strings.Contains(p, strings.Repeat("x", 200)) {
		t.Error("long prompt not clipped")
	}
}

func TestAISearchCmd(t *testing.T) {
	orig := runAichat
	defer func() { runAichat = orig }()
	ss := []*Session{{ID: "a"}, {ID: "b"}, {ID: "c"}}

	runAichat = func(ctx context.Context, model, input string) (string, error) {
		if model != "m1" || !strings.Contains(input, "QUERY: q") {
			t.Errorf("bad call model=%q", model)
		}
		return "[2, 0]", nil
	}
	msg := aiSearchCmd(7, "m1", "q", ss)().(aiResultMsg)
	if msg.err != nil || msg.seq != 7 || len(msg.hits) != 2 || msg.hits[0].ID != "c" || msg.hits[1].ID != "a" {
		t.Fatalf("got %+v", msg)
	}

	runAichat = func(context.Context, string, string) (string, error) { return "", errors.New("boom") }
	if msg := aiSearchCmd(1, "", "q", ss)().(aiResultMsg); msg.err == nil {
		t.Fatal("want error")
	}
}

func TestModelAIFlow(t *testing.T) {
	ss := []*Session{
		{ID: "a", Profile: "work", Title: "alpha"},
		{ID: "b", Profile: "personal", Title: "beta"},
		{ID: "c", Profile: "work", Title: "gamma"},
	}
	for _, s := range ss {
		s.buildHaystack()
	}
	m := newModel(ss, []Profile{{Name: "work"}, {Name: "personal"}}, "", 0)
	m.input.SetValue("something vague")
	m.aiSeq, m.aiBusy = 3, true

	// stale reply ignored
	r, _ := m.Update(aiResultMsg{seq: 2, hits: ss[:1]})
	m = r.(model)
	if !m.aiBusy || m.aiActive {
		t.Fatal("stale reply applied")
	}
	r, _ = m.Update(aiResultMsg{seq: 3, hits: []*Session{ss[2], ss[1]}})
	m = r.(model)
	if !m.aiActive || len(m.shown) != 2 || m.shown[0].ID != "c" {
		t.Fatalf("ai hits not shown: %+v", m.shown)
	}
	// profile filter applies to AI hits
	m.pf = 1 // work
	m.refilter()
	if len(m.shown) != 1 || m.shown[0].ID != "c" {
		t.Fatalf("profile filter on ai hits: %+v", m.shown)
	}
	// esc leaves AI mode, keeps query
	m.pf = 0
	r, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = r.(model)
	if m.aiActive || m.input.Value() == "" {
		t.Fatal("esc should exit ai mode only")
	}
}

func TestAutoAIDebounce(t *testing.T) {
	ss := []*Session{{ID: "a", Profile: "work", Title: "alpha"}, {ID: "b", Profile: "work", Title: "beta"}}
	for _, s := range ss {
		s.buildHaystack()
	}
	m := newModel(ss, []Profile{{Name: "work"}}, "", 10*time.Millisecond)
	m.input.SetValue("oauth bug")
	m.typeSeq = 5

	// stale pause ignored
	r, cmd := m.Update(typingPausedMsg{seq: 4})
	if m = r.(model); m.aiBusy || cmd != nil {
		t.Fatal("stale pause fired")
	}
	// cached query applied instantly, no aichat call
	m.aiCache["oauth bug"] = []*Session{ss[1]}
	r, cmd = m.Update(typingPausedMsg{seq: 5})
	m = r.(model)
	if cmd != nil || !m.aiActive || len(m.shown) != 1 || m.shown[0].ID != "b" {
		t.Fatalf("cache not used: cmd=%v shown=%+v", cmd != nil, m.shown)
	}
	// too-short query ignored
	m.cancelAI()
	m.input.SetValue("ab")
	if r, _ = m.Update(typingPausedMsg{seq: 5}); r.(model).aiBusy || r.(model).aiActive {
		t.Fatal("short query fired")
	}
	// typing bumps seq
	r, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("c")})
	if r.(model).typeSeq != 6 {
		t.Fatal("typeSeq not bumped")
	}
}
