package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// twoTopicSession: 8 exchanges about mail, then 8 about kitty, with "gc"
// noise between; ex are the exchange vectors on two axes.
func twoTopicSession() (*Session, [][]float32) {
	s := &Session{ID: "t", CWD: "/x", Updated: time.Now()}
	var ex [][]float32
	for i := range 16 {
		p, v := fmt.Sprintf("fix the imap inbox sync issue number %d please", i), []float32{1, 0}
		if i >= 8 {
			p, v = fmt.Sprintf("make the kitty terminal window title work %d now", i), []float32{0, 1}
		}
		if i == 5 || i == 12 {
			p = "gc" // not substantive: never starts a topic
		}
		s.Prompts = append(s.Prompts, p)
		s.Replies = append(s.Replies, "done")
		ex = append(ex, v)
	}
	return s, ex
}

func TestSplitTopics(t *testing.T) {
	s, ex := twoTopicSession()
	ts := splitTopics(s, ex)
	if len(ts) != 2 || ts[0].Start != 0 || ts[1].Start != 8 || ts[1].End != 16 {
		t.Fatalf("topics = %+v", ts)
	}
	if !strings.HasPrefix(ts[1].Title, "make the kitty terminal") {
		t.Errorf("title = %q", ts[1].Title)
	}
	s.topics = ts
	if s.topicOf(8) != 0 || s.topicOf(9) != 1 || s.topicOf(0) != -1 { // turns are 1-based
		t.Errorf("topicOf: %d %d %d", s.topicOf(8), s.topicOf(9), s.topicOf(0))
	}
	// one topic all along, or too short to split: nil
	same := make([][]float32, len(ex))
	for i := range same {
		same[i] = []float32{1, 0}
	}
	if ts := splitTopics(s, same); ts != nil {
		t.Errorf("uniform session split into %+v", ts)
	}
	short := &Session{Prompts: s.Prompts[:6]}
	if ts := splitTopics(short, ex[:6]); ts != nil {
		t.Errorf("short session split into %+v", ts)
	}
}

func TestRowsAreTopics(t *testing.T) {
	s, ex := twoTopicSession()
	s.Title = "mail work"
	s.topics = splitTopics(s, ex)
	other := &Session{ID: "o", Title: "kitty config", Prompts: []string{"kitty fonts"}, Updated: time.Now()}
	e := NewEngine([]*Session{s, other})

	rows, _ := e.Rows("kitty terminal window", time.Now(), nil)
	if len(rows) == 0 || rows[0] != (Row{s, 1}) {
		t.Fatalf("rows = %+v", rows)
	}
	if rows[0].Title() != s.topics[1].Title {
		t.Errorf("row title = %q", rows[0].Title())
	}
	// title-only hit on a multi-topic session folds into its best topic
	rows, _ = e.Rows("mail imap", time.Now(), nil)
	if len(rows) != 1 || rows[0] != (Row{s, 0}) {
		t.Errorf("mail rows = %+v", rows)
	}
	// whole-session row for a session without topics; latest topic as title
	if (Row{other, -1}).Title() != "kitty config" || !strings.HasPrefix((Row{s, -1}).Title(), "make the kitty") {
		t.Errorf("whole-session titles %q %q", (Row{other, -1}).Title(), (Row{s, -1}).Title())
	}
}

func TestTitler(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "config.yaml")
	os.WriteFile(cfg, []byte(`
summary:
  endpoint: http://gpu:11434/v1
  model: qwen3:8b
  reasoning: none
  parallel: 4
  fallbacks:
    - endpoint: http://cpu:11435/v1
      model: small
`), 0o644)
	ends := loadLLMEndpoints(cfg)
	if len(ends) != 2 || ends[0].Model != "qwen3:8b" || ends[0].Reasoning != "none" || ends[1].Endpoint != "http://cpu:11435/v1" {
		t.Fatalf("endpoints = %+v", ends)
	}

	s, ex := twoTopicSession()
	s.topics = splitTopics(s, ex)
	tl := newTitler(ends, filepath.Join(dir, "titles.json"))
	var asked []string
	tl.chat = func(_ context.Context, e llmEndpoint, _, user string) (string, error) {
		asked = append(asked, e.Endpoint)
		if e.Endpoint == "http://gpu:11434/v1" {
			return "", fmt.Errorf("dial timeout") // off: fall back
		}
		if strings.Contains(user, "gc") {
			t.Errorf("non-substantive prompt sent: %q", user)
		}
		return "<think>x</think>\n\"Title: Kitty window titles.\"\nmore", nil
	}
	got, err := tl.Title(context.Background(), s, s.topics[1])
	if err != nil || got != "Kitty window titles" {
		t.Fatalf("title %q %v", got, err)
	}
	if strings.Join(asked, " ") != "http://gpu:11434/v1 http://cpu:11435/v1" {
		t.Errorf("asked %v", asked)
	}
	// down endpoint is skipped for a while; cache answers repeats
	asked = nil
	tl.Title(context.Background(), s, s.topics[0])
	if len(asked) != 1 || asked[0] != "http://cpu:11435/v1" {
		t.Errorf("after failure asked %v", asked)
	}
	tl.Save()
	tl2 := newTitler(ends, filepath.Join(dir, "titles.json"))
	if v, ok := tl2.Cached(topicKey(s, s.topics[1])); !ok || v != "Kitty window titles" {
		t.Errorf("cache reload %q %v", v, ok)
	}
	// a grown topic gets a new key
	grown := s.topics[1]
	s.Prompts = append(s.Prompts, "one more kitty thing to fix today")
	grown.End++
	if topicKey(s, grown) == topicKey(s, s.topics[1]) {
		t.Error("key should change when the topic grows")
	}
}
