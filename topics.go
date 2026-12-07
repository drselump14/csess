package main

import (
	"math"
	"regexp"
	"strings"
)

// A long session often holds several unrelated jobs. Topics split it into
// runs of exchanges about one thing, found locally from the per-exchange
// meaning vectors (TextTiling): where the exchanges before a point and the
// ones after it are least alike, a new topic starts. Search ranks topics,
// so a hit inside topic 4 of a 12-topic session shows topic 4's title.

// Topic is exchanges [Start, End) of a session (0-based).
type Topic struct {
	Start, End int
	Title      string // first real prompt, until a model names it
	Named      bool   // Title came from the model (titler.go)
}

const (
	tileK        = 3 // exchanges compared on each side of a possible cut
	minTopicLen  = 4 // exchanges; shorter runs stay with their neighbours
	minTopicSubs = 2 * tileK
)

// substantive reports whether a prompt can start a topic: not "yes", "gc",
// a /command, or the summary Claude Code writes when it continues a
// conversation that ran out of context.
func substantive(p string) bool {
	p = oneLine(p)
	if strings.HasPrefix(p, "/") || strings.HasPrefix(p, "This session is being continued") || strings.HasPrefix(p, "<") {
		return false
	}
	return len(strings.Fields(p)) >= 4 || len([]rune(p)) >= 15 && len(tokenize(p)) >= 6
}

// splitTopics cuts a session into topics from its exchange vectors (ex[i]
// = exchange i). It returns nil when the session reads as one topic.
func splitTopics(s *Session, ex [][]float32) []Topic {
	if len(ex) != len(s.Prompts) {
		return nil
	}
	var idx []int // substantive exchanges
	for i, p := range s.Prompts {
		if substantive(p) && len(ex[i]) > 0 {
			idx = append(idx, i)
		}
	}
	if len(idx) < 2*minTopicSubs {
		return nil
	}
	// similarity of the tileK substantive exchanges before each point to
	// the tileK after it
	type gap struct {
		at  int // exchange index the next topic would start at
		sim float64
	}
	var gs []gap
	for j := tileK; j+tileK <= len(idx); j++ {
		l := meanVec(ex, idx[j-tileK:j])
		r := meanVec(ex, idx[j:j+tileK])
		gs = append(gs, gap{idx[j], float64(dot(l, r))})
	}
	// depth: how far the similarity dips below the peaks on both sides
	depth := make([]float64, len(gs))
	var mean float64
	for q := range gs {
		l, r := gs[q].sim, gs[q].sim
		for a := q - 1; a >= 0 && gs[a].sim >= l; a-- {
			l = gs[a].sim
		}
		for a := q + 1; a < len(gs) && gs[a].sim >= r; a++ {
			r = gs[a].sim
		}
		depth[q] = (l - gs[q].sim) + (r - gs[q].sim)
		mean += depth[q]
	}
	mean /= float64(len(depth))
	var sd float64
	for _, d := range depth {
		sd += (d - mean) * (d - mean)
	}
	cut := mean + math.Sqrt(sd/float64(len(depth)))/2

	var starts []int
	last := 0
	for q, d := range depth {
		if d > cut && gs[q].at-last >= minTopicLen && len(s.Prompts)-gs[q].at >= minTopicLen {
			starts = append(starts, gs[q].at)
			last = gs[q].at
		}
	}
	if len(starts) == 0 {
		return nil
	}
	starts = append([]int{0}, starts...)
	out := make([]Topic, len(starts))
	for i, st := range starts {
		end := len(s.Prompts)
		if i+1 < len(starts) {
			end = starts[i+1]
		}
		out[i] = Topic{Start: st, End: end, Title: firstPromptTitle(s, st, end)}
	}
	return out
}

func meanVec(ex [][]float32, idx []int) []float32 {
	var out []float32
	for _, i := range idx {
		if out == nil {
			out = make([]float32, len(ex[i]))
		}
		for d, x := range ex[i] {
			out[d] += x
		}
	}
	var n float64
	for _, x := range out {
		n += float64(x * x)
	}
	if n = math.Sqrt(n); n > 0 {
		for d := range out {
			out[d] /= float32(n)
		}
	}
	return out
}

var reNoise = regexp.MustCompile(`\[Image #\d+\]|\[Pasted text[^\]]*\]`)

// firstPromptTitle is the first substantive prompt of [start, end), as a
// title until the model names the topic.
func firstPromptTitle(s *Session, start, end int) string {
	for i := start; i < end; i++ {
		if substantive(s.Prompts[i]) {
			return firstLine(strings.TrimSpace(reNoise.ReplaceAllString(oneLine(s.Prompts[i]), "")), 90)
		}
	}
	return firstLine(oneLine(s.Prompts[start]), 90)
}

// topicOf is the topic holding exchange turn (1-based); -1 for the meta
// unit (turn 0) or a session without topics.
func (s *Session) topicOf(turn int) int {
	if turn <= 0 {
		return -1
	}
	for i, t := range s.topics {
		if turn-1 >= t.Start && turn-1 < t.End {
			return i
		}
	}
	return -1
}

// Row is one search result: a topic of a session, or the whole session
// (Topic -1: no topics, or matched on its title/notes).
type Row struct {
	S     *Session
	Topic int
}

// topic is r's topic, nil for a whole-session row.
func (r Row) topic() *Topic {
	if r.Topic < 0 || r.Topic >= len(r.S.topics) {
		return nil
	}
	return &r.S.topics[r.Topic]
}

// Title is the row's headline: the topic's title, else the session's (a
// /rename title always wins for a whole session).
func (r Row) Title() string {
	if t := r.topic(); t != nil {
		return t.Title
	}
	if len(r.S.topics) > 1 && !r.S.Named {
		return r.S.topics[len(r.S.topics)-1].Title // what it's about lately
	}
	return r.S.Headline()
}
