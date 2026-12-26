package main

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestSplitPhrases(t *testing.T) {
	for _, c := range []struct {
		q, rest string
		want    []string
	}{
		{`fix "OAuth  Redirect" bug`, "fix bug", []string{"oauth redirect"}},
		{`“last week” "a" deploy`, "deploy", []string{"last week", "a"}},
		{`fix "oauth redi`, "fix oauth redi", nil}, // still typing
		{`"" x`, "x", nil},
	} {
		ps, rest := splitPhrases(c.q)
		var got []string
		for _, p := range ps {
			got = append(got, p.text)
		}
		if !reflect.DeepEqual(got, c.want) || strings.Join(strings.Fields(rest), " ") != c.rest {
			t.Errorf("splitPhrases(%q) = %q, %q", c.q, got, rest)
		}
	}
}

func TestPhraseSearch(t *testing.T) {
	now := time.Now()
	mk := func(id, title, prompt string) *Session {
		return &Session{ID: id, Title: title, CWD: "/u/repos/x" + id, Prompts: []string{prompt}, Updated: now}
	}
	e := NewEngine([]*Session{
		mk("long", "one", "rewrite authentication middleware"),
		mk("word", "two", "the auth_token expired"),
		mk("flag", "three", "run it with --num\n 3000 please"),
		mk("apart", "four", "num is 3000 or 3000 --num"),
		mk("jp", "五", "認証エラーの修正"),
		mk("title", "Plan C rollout", "ship last week notes"),
	})
	for q, want := range map[string]string{
		`"auth"`:              "word",
		`"AUTH" zzzz`:         "word",
		`"--num 3000"`:        "flag",
		`"証"`:                 "jp",
		`"証エラー"`:              "jp",
		`"c"`:                 "title",
		`"plan c" ship`:       "title",
		`"last week"`:         "title",
		`"auth" "middleware"`: "",
		`"nowhere" auth`:      "",
	} {
		var got []string
		for _, s := range e.Search(q, now) {
			got = append(got, s.ID)
		}
		if strings.Join(got, ",") != want {
			t.Errorf("%s = %v, want %s", q, got, want)
		}
	}
}

func TestPhraseHighlight(t *testing.T) {
	s := &Session{ID: "s", Title: "t", Prompts: []string{"num é then --NUM 3000 and run"}, Updated: time.Now()}
	x := NewEngine([]*Session{s}).Explainer(`run "--num 3000"`)
	h, ok := x.Match(s.Prompts[0])
	if !ok || h.Words() != 2 || len(h.Spans) != 2 {
		t.Fatalf("hit = %+v", h)
	}
	if sp := h.Spans[0]; string([]rune(h.Text)[sp[0]:sp[1]]) != "--NUM 3000" {
		t.Errorf("span = %v", sp)
	}
}
