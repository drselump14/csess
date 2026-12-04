package main

import (
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

func TestTokenSpans(t *testing.T) {
	text := "Fix kitty-window 認証エラー"
	r := []rune(text)
	var got []string
	for _, sp := range tokenSpans(text) {
		if strings.ToLower(string(r[sp.a:sp.b])) != sp.t {
			t.Errorf("span %d:%d = %q, token %q", sp.a, sp.b, string(r[sp.a:sp.b]), sp.t)
		}
		got = append(got, sp.t)
	}
	if strings.Join(got, " ") != strings.Join(tokenize(text), " ") {
		t.Errorf("tokenSpans %v != tokenize %v", got, tokenize(text))
	}
}

func TestHeadline(t *testing.T) {
	cases := map[string]string{
		"Chat switcher ordering: the user wants unread chats first.": "Chat switcher ordering",
		"Fix it: short":            "Fix it: short", // first clause too short to stand alone
		"Restart the wacli daemon": "Restart the wacli daemon",
	}
	for in, want := range cases {
		if got := headline(in); got != want {
			t.Errorf("headline(%q) = %q, want %q", in, got, want)
		}
	}

	s := &Session{Title: "Sharp humidifier placement", Prompts: []string{"where to put humidifier", "yes", "also ask me where did i sleep"}}
	if s.Headline() != s.Title || s.Activity() != "also ask me where did i sleep" {
		t.Errorf("no mem: headline %q activity %q", s.Headline(), s.Activity())
	}
	s.mem = &Mem{Summaries: []MemSummary{{Request: "Sleep feedback question in climate_pilot: committed and deployed"}}, Obs: []MemObs{{Title: "Deployed where-slept question"}}}
	if s.Headline() != "Sleep feedback question in climate_pilot" || s.Activity() != "Deployed where-slept question" {
		t.Errorf("mem: headline %q activity %q", s.Headline(), s.Activity())
	}
	s.Named = true
	if s.Headline() != s.Title {
		t.Errorf("/rename title must win, got %q", s.Headline())
	}
}

func TestExplainHits(t *testing.T) {
	s := &Session{
		Title:   "csess open callback",
		CWD:     "/x/csess",
		Prompts: []string{"add option callback", "open it in a new kitty window from alfred"},
	}
	e := NewEngine([]*Session{s})
	x := e.Explainer("kitty alfred")
	hs := x.Hits(s)
	if len(hs) != 1 || hs[0].Field != "prompt 2" {
		t.Fatalf("hits = %+v", hs)
	}
	if got, total := x.Terms(hs); got != 2 || total != 2 {
		t.Errorf("terms %d/%d", got, total)
	}
	r := []rune(hs[0].Text)
	var words []string
	for _, sp := range hs[0].Spans {
		words = append(words, string(r[sp[0]:sp[1]]))
	}
	if strings.Join(words, ",") != "kitty,alfred" {
		t.Errorf("spans cover %v", words)
	}
	// prefix match is explained too ("call" → "callback"), title outranks prompt
	hs = e.Explainer("call").Hits(s)
	if len(hs) < 2 || hs[0].Field != "title" {
		t.Errorf("prefix hits = %+v", hs)
	}
	if e.Explainer("today") != nil {
		t.Error("time-only query should have no explainer")
	}
}

func TestSnippet(t *testing.T) {
	text := strings.Repeat("filler words here ", 10) + "the kitty window part"
	h := Hit{Text: text, Spans: [][2]int{{len([]rune(text)) - 16, len([]rune(text)) - 11}}}
	out := ansi.Strip(snippet(h, 40, lipgloss.NewStyle(), lipgloss.NewStyle()))
	if !strings.Contains(out, "kitty") || !strings.HasPrefix(out, "…") || lipgloss.Width(out) > 40 {
		t.Errorf("snippet = %q", out)
	}
}
