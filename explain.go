package main

import (
	"fmt"
	"math/bits"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

// Headline is what the session is about now. Claude's ai-title is written
// from the opening prompts, so a long or /clear-reused session drifts away
// from it; claude-mem's latest request tracks the current work instead. A
// /rename title always wins.
func (s *Session) Headline() string {
	if !s.Named && s.mem != nil {
		if h := headline(s.mem.Latest().Request); h != "" {
			return h
		}
	}
	return s.Title
}

// Activity is one line on the latest work: claude-mem's newest observation,
// else the last prompt with some substance ("yes", "ok fix it" are skipped).
func (s *Session) Activity() string {
	if s.mem != nil && len(s.mem.Obs) > 0 {
		return s.mem.Obs[len(s.mem.Obs)-1].Title
	}
	for i := len(s.Prompts) - 1; i > 0; i-- { // [0] is what the title came from
		p := oneLine(s.Prompts[i])
		if !strings.HasPrefix(p, "/") && (len(strings.Fields(p)) >= 4 || utf8.RuneCountInString(p) >= 15 && len(tokenize(p)) >= 6) {
			return p
		}
	}
	return ""
}

// headline turns a claude-mem request sentence into a title: its first
// clause, when that is long enough to say something.
func headline(req string) string {
	r := oneLine(req)
	cut := len(r)
	for _, sep := range []string{". ", ": ", "; ", " — ", "。"} {
		if i := strings.Index(r, sep); i >= 12 && i < cut {
			cut = i
		}
	}
	return clip(strings.TrimRight(r[:cut], ".。"), 100)
}

// Hit is one place in a session where query terms occur.
type Hit struct {
	Field string   // "title", "prompt 3", "reply 3", "tool 3", "mem request", ...
	Turn  int      // the exchange it is in (1-based), 0 = not in one
	Text  string   // field text, whitespace collapsed
	Spans [][2]int // rune ranges of the matched tokens
	spanQ []int    // which query term each span matched
	terms uint64   // which query terms matched (bit per term)
	score float64
}

// Explainer finds why sessions match one query, caching per session.
type Explainer struct {
	quoted []phrase             // the query's first terms
	exp    []map[string]float64 // per word after them: indexed token → factor
	cache  map[*Session][]Hit
}

// Explainer for query (nil when it has no search terms).
func (e *Engine) Explainer(query string) *Explainer {
	quoted, unquoted := splitPhrases(query)
	words, _, _ := parseQuery(unquoted, time.Now())
	if len(quoted)+len(words) == 0 {
		return nil
	}
	quoted = quoted[:min(len(quoted), 64)]
	words = words[:min(len(words), 64-len(quoted))]
	x := &Explainer{quoted: quoted, cache: map[*Session][]Hit{}}
	for _, t := range words {
		x.exp = append(x.exp, e.expand(t))
	}
	return x
}

// Terms reports how many of the query's terms the hits cover.
func (x *Explainer) Terms(hs []Hit) (matched, total int) {
	var all uint64
	for _, h := range hs {
		all |= h.terms
	}
	return bits.OnesCount64(all), len(x.quoted) + len(x.exp)
}

// Hits returns where s matches, best first: fields matching more query
// terms, then heavier fields (as weighted in the index).
func (x *Explainer) Hits(s *Session) []Hit {
	if x == nil {
		return nil
	}
	if hs, ok := x.cache[s]; ok {
		return hs
	}
	var hs []Hit
	turn := 0
	add := func(field, text string, w float64) {
		if h, ok := x.Match(text); ok {
			h.Field, h.Turn = field, turn
			h.score = float64(bits.OnesCount64(h.terms))*10 + h.score + w
			hs = append(hs, h)
		}
	}
	add("title", s.Title, wTitle)
	add("dir", strings.Join([]string{shortPath(s.CWD), s.Branch, s.Profile, s.ID}, " "), wMeta)
	if s.mem != nil {
		for i := len(s.mem.Summaries) - 1; i >= 0; i-- {
			m := s.mem.Summaries[i]
			for _, f := range []struct{ k, v string }{
				{"request", m.Request}, {"completed", m.Completed}, {"learned", m.Learned},
				{"investigated", m.Investigated}, {"next", m.NextSteps}, {"notes", m.Notes},
			} {
				add("mem "+f.k, f.v, wMemSum)
			}
		}
		for i := len(s.mem.Obs) - 1; i >= 0; i-- {
			o := s.mem.Obs[i]
			add("mem "+o.Type, o.Title+" — "+o.Subtitle, wMemObs)
			for _, f := range o.Facts {
				add("mem fact", f, wMemFact)
			}
		}
	}
	for i := len(s.Prompts) - 1; i >= 0; i-- {
		turn = i + 1
		add(fmt.Sprintf("prompt %d", i+1), s.Prompts[i], wPrompt)
		if i < len(s.Replies) {
			add(fmt.Sprintf("reply %d", i+1), s.Replies[i], wReply)
		}
		if i < len(s.Tools) {
			for _, t := range strings.Split(s.Tools[i], "\n") {
				add(fmt.Sprintf("tool %d", i+1), t, wTool)
			}
		}
	}
	sort.SliceStable(hs, func(a, b int) bool { return hs[a].score > hs[b].score })
	x.cache[s] = hs
	return hs
}

// Match finds the query's terms in text (whitespace collapsed); ok is
// false when none occur. A nil Explainer matches nothing.
func (x *Explainer) Match(text string) (h Hit, ok bool) {
	h.Text = oneLine(text)
	if x == nil || h.Text == "" {
		return h, false
	}
	type span struct{ a, b, q int }
	var spans []span
	hit := func(a, b, q int, f float64) {
		spans = append(spans, span{a, b, q})
		if h.terms&(1<<q) == 0 {
			h.score += f
		}
		h.terms |= 1 << q
	}
	for qi, p := range x.quoted {
		for _, m := range p.find(h.Text) {
			a := utf8.RuneCountInString(h.Text[:m[0]])
			hit(a, a+utf8.RuneCountInString(h.Text[m[0]:m[1]]), qi, 1)
		}
	}
	for _, tk := range tokenSpans(h.Text) {
		for i, ex := range x.exp {
			if f, ok := ex[tk.t]; ok {
				hit(tk.a, tk.b, len(x.quoted)+i, f)
			}
		}
	}
	sort.SliceStable(spans, func(i, j int) bool { return spans[i].a < spans[j].a }) // densest wants text order
	for _, sp := range spans {
		h.Spans = append(h.Spans, [2]int{sp.a, sp.b})
		h.spanQ = append(h.spanQ, sp.q)
	}
	return h, h.terms != 0
}

// Words is how many distinct query words h contains.
func (h Hit) Words() int { return bits.OnesCount64(h.terms) }

// densest is the rune offset of the span that starts the n-rune window
// holding the most distinct query words (earliest on ties); -1 without spans.
func (h Hit) densest(n int) int {
	best, bestN := -1, 0
	for i, sp := range h.Spans {
		var seen uint64
		for j := i; j < len(h.Spans) && h.Spans[j][0] < sp[0]+n; j++ {
			if j < len(h.spanQ) {
				seen |= 1 << h.spanQ[j]
			}
		}
		if c := bits.OnesCount64(seen); c > bestN {
			best, bestN = sp[0], c
		}
	}
	return best
}

// excerpt is about n runes of h.Text around its densest cluster of matches
// (from the start when none), matched tokens in hl, for wrapping over several lines.
func excerpt(h Hit, n int, hl, base lipgloss.Style) string {
	r := []rune(h.Text)
	mark := make([]bool, len(r))
	for _, sp := range h.Spans {
		for i := sp[0]; i < sp[1] && i < len(r); i++ {
			mark[i] = true
		}
	}
	first := h.densest(n / 2)
	start := 0
	if first > n/4 {
		start = first - n/4
		for k := 0; k < 12 && start > 0 && r[start-1] != ' '; k++ {
			start--
		}
	}
	end := min(len(r), start+n)
	var b strings.Builder
	if start > 0 {
		b.WriteString(base.Render("…"))
	}
	for i := start; i < end; {
		j := i
		for j < end && mark[j] == mark[i] {
			j++
		}
		st := base
		if mark[i] {
			st = hl
		}
		b.WriteString(st.Render(string(r[i:j])))
		i = j
	}
	if end < len(r) {
		b.WriteString(base.Render("…"))
	}
	return b.String()
}

// snippet renders h.Text as at most width cells around its first match,
// matched tokens in hl.
func snippet(h Hit, width int, hl, base lipgloss.Style) string {
	r := []rune(h.Text)
	mark := make([]bool, len(r))
	first := len(r)
	for _, sp := range h.Spans {
		first = min(first, sp[0])
		for i := sp[0]; i < sp[1] && i < len(r); i++ {
			mark[i] = true
		}
	}
	start := 0
	// shift only when the first match wouldn't fit (runes ≈ cells; CJK is 2)
	if lead := width / 4; first > lead && lipgloss.Width(string(r[:min(len(r), first+12)])) > width {
		start = first - lead
		// back up to a word start, at most a few runes
		for k := 0; k < 8 && start > 0 && r[start-1] != ' '; k++ {
			start--
		}
	}
	var b strings.Builder
	if start > 0 {
		b.WriteString(base.Render("…"))
	}
	for i := start; i < len(r); {
		j := i
		for j < len(r) && mark[j] == mark[i] {
			j++
		}
		st := base
		if mark[i] {
			st = hl
		}
		b.WriteString(st.Render(string(r[i:j])))
		i = j
	}
	return ansi.Truncate(b.String(), width, "…")
}
