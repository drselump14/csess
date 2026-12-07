package main

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestTokenize(t *testing.T) {
	got := tokenize("Fix OAuth-login a 2 bug in auth.go 認証エラー")
	want := []string{"fix", "oauth", "login", "2", "bug", "in", "auth", "go", "認証", "証エ", "エラ", "ラー"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("tokenize = %v", got)
	}
}

func TestWithin1(t *testing.T) {
	for _, c := range []struct {
		a, b string
		ok   bool
	}{
		{"oauth", "oauth", true}, {"oauth", "oath", true}, {"oauth", "oautth", true},
		{"oauth", "oaugh", true}, {"oauth", "ouath", true}, {"oauth", "ohaut", false}, {"oauth", "oa", false},
	} {
		if within1([]rune(c.a), []rune(c.b)) != c.ok {
			t.Errorf("within1(%q,%q) != %v", c.a, c.b, c.ok)
		}
	}
}

func TestParseQuery(t *testing.T) {
	now := time.Date(2026, 11, 25, 15, 0, 0, 0, time.Local) // Wednesday
	day := func(m time.Month, d int) time.Time { return time.Date(2026, m, d, 0, 0, 0, 0, time.Local) }
	cases := []struct {
		q        string
		terms    []string
		from, to time.Time
	}{
		{"where did I fix the oauth bug", []string{"fix", "oauth", "bug"}, time.Time{}, time.Time{}},
		{"oauth yesterday", []string{"oauth"}, day(11, 24), day(11, 25)},
		{"last week terraform", []string{"terraform"}, day(11, 16), day(11, 23)},
		{"this month", nil, day(11, 1), now},
		{"dec deploy", []string{"deploy"}, time.Date(2025, 12, 1, 0, 0, 0, 0, time.Local), time.Date(2026, 1, 1, 0, 0, 0, 0, time.Local)},
		{"3d", nil, day(11, 22), now},
		{"how to", []string{"how", "to"}, time.Time{}, time.Time{}},
	}
	for _, c := range cases {
		terms, from, to := parseQuery(c.q, now)
		if !reflect.DeepEqual(terms, c.terms) || !from.Equal(c.from) || !to.Equal(c.to) {
			t.Errorf("parseQuery(%q) = %v %v %v", c.q, terms, from, to)
		}
	}
}

func TestEngineSearch(t *testing.T) {
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.Local)
	mk := func(id, title, prompt string, ago time.Duration) *Session {
		return &Session{ID: id, Title: title, Prompts: []string{prompt}, Profile: "work",
			Started: now.Add(-ago - time.Hour), Updated: now.Add(-ago)}
	}
	ss := []*Session{
		mk("new", "Grocery app", "add checkbox; mention oauth once", time.Hour),
		mk("title", "Fix OAuth redirect loop", "login loops after google sign in", 10*24*time.Hour),
		mk("both", "Terraform bucket", "oauth redirect for terraform provider", 5*24*time.Hour),
		mk("jp", "認証エラーの修正", "ログインできない", 2*24*time.Hour),
		mk("old", "Authentication refactor", "rewrite authentication middleware", 60*24*time.Hour),
	}
	e := NewEngine(ss)
	ids := func(q string) string {
		var out []string
		for _, s := range e.Search(q, now) {
			out = append(out, s.ID)
		}
		return strings.Join(out, ",")
	}
	if got := ids("oauth"); !strings.HasPrefix(got, "title,") || !strings.Contains(got, "new") {
		t.Errorf("title match should rank first: %s", got)
	}
	if got := ids("oauth redirect"); !strings.HasPrefix(got, "title,both") {
		t.Errorf("multi-term: %s", got)
	}
	if got := ids("auth"); got != "old" {
		t.Errorf("prefix: %s", got)
	}
	if got := ids("terrafrom"); got != "both" {
		t.Errorf("typo: %s", got)
	}
	if got := ids("認証"); got != "jp" {
		t.Errorf("cjk: %s", got)
	}
	if got := ids("oauth 3d"); got != "new" {
		t.Errorf("date filter: %s", got)
	}
	if got := ids(""); got != "new,title,both,jp,old" {
		t.Errorf("empty keeps order: %s", got)
	}
	if got := ids("zzzz"); got != "" {
		t.Errorf("no match: %s", got)
	}
}

func TestExchangeUnits(t *testing.T) {
	now := time.Now()
	// long session: the words appear, but in different exchanges
	scattered := &Session{ID: "s", Title: "misc", Updated: now,
		Prompts: []string{"check logs", "tune things", "other"},
		Replies: []string{"ran it with --num 3000", "now in parallel mode", "ollama is installed"}}
	// the words together, in Claude's reply and a command it ran
	exact := &Session{ID: "e", Title: "bazzite setup", Updated: now.Add(-48 * time.Hour),
		Prompts: []string{"serve 4 at once"},
		Replies: []string{"Set OLLAMA_NUM_PARALLEL=4 in the service."},
		Tools:   []string{"systemctl edit ollama"}}
	e := NewEngine([]*Session{scattered, exact})
	r := e.Search("OLLAMA_NUM_PARALLEL", now)
	if len(r) == 0 || r[0] != exact {
		t.Fatalf("exact identifier should rank first: %v", titles(r))
	}
	if e.BestTurn(Row{exact, -1}) != 1 {
		t.Errorf("best turn = %d, want 1", e.BestTurn(Row{exact, -1}))
	}
	// commands Claude ran are searchable
	if r := e.Search("systemctl", now); len(r) != 1 || r[0] != exact {
		t.Errorf("tool search = %v", titles(r))
	}
	// adjacency: "parallel mode" typed in order beats the same words apart
	apart := &Session{ID: "a", Title: "x", Updated: now, Prompts: []string{"p"}, Replies: []string{"mode is set; parallel later"}}
	e = NewEngine([]*Session{apart, scattered})
	if r := e.Search("parallel mode", now); len(r) < 2 || r[0] != scattered {
		t.Errorf("phrase order = %v", titles(r))
	}
}

func TestFieldOrder(t *testing.T) {
	now := time.Now()
	// content mentions the word many times, and is newest
	content := &Session{ID: "c", Title: "misc work", CWD: "/u/repos/other", Updated: now,
		Prompts: []string{"humidifier humidifier humidifier"}, Replies: []string{"humidifier advice"}}
	folder := &Session{ID: "f", Title: "sensors", CWD: "/u/repos/humidifier", Updated: now.Add(-72 * time.Hour),
		Prompts: []string{"read the sensor"}}
	name := &Session{ID: "n", Title: "Humidifier placement", CWD: "/u/repos/home", Updated: now.Add(-240 * time.Hour),
		Prompts: []string{"where to put it"}}
	e := NewEngine([]*Session{content, folder, name})
	if r := e.Search("humidifier", now); len(r) != 3 || r[0] != name || r[1] != folder || r[2] != content {
		t.Errorf("order = %v, want name, folder, content", titles(r))
	}

	// a perfect hit can combine fields: folder "csess" + one exchange
	inDir := &Session{ID: "d", Title: "search work", CWD: "/u/repos/csess", Updated: now.Add(-96 * time.Hour),
		Prompts: []string{"misc", "split sessions into topics named by bazzite"}}
	elsewhere := &Session{ID: "x", Title: "notes", CWD: "/u/repos/mailsync", Updated: now,
		Prompts: []string{"bazzite topics", "csess"}}
	e = NewEngine([]*Session{elsewhere, inDir})
	if r := e.Search("csess topics bazzite", now); len(r) == 0 || r[0] != inDir {
		t.Errorf("folder + exchange = %v, want search work first", titles(r))
	}
}
