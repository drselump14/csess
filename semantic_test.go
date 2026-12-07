package main

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeSem embeds text onto 3 axes: slow/performance, mail, kitty.
func fakeSem(ss []*Session) *Semantic {
	axes := [][]string{{"slow", "performance", "lag", "sluggish"}, {"mail", "imap", "inbox"}, {"kitty", "terminal"}}
	emb := func(t string) []float32 {
		t = strings.ToLower(t)
		v := make([]float32, len(axes))
		var n float32
		for i, ws := range axes {
			for _, w := range ws {
				if strings.Contains(t, w) {
					v[i]++
				}
			}
			n += v[i] * v[i]
		}
		if n == 0 {
			return v
		}
		for i := range v {
			v[i] /= float32(sqrt(float64(n)))
		}
		return v
	}
	sem := &Semantic{embed: emb, vecs: map[*Session][][]float32{}}
	for _, s := range ss {
		for _, t := range chunkTexts(s) {
			sem.vecs[s] = append(sem.vecs[s], emb(t))
		}
	}
	return sem
}

func sqrt(x float64) float64 {
	z := x
	for range 30 {
		z = (z + x/z) / 2
	}
	return z
}

func TestHybrid(t *testing.T) {
	now := time.Now()
	lag := &Session{ID: "a", Title: "Mac performance slowdown", Prompts: []string{"everything lags"}, Updated: now}
	noise := &Session{ID: "b", Title: "Matter server", Prompts: []string{"the computer froze once"}, Updated: now}
	mail := &Session{ID: "c", Title: "imap inbox", Prompts: []string{"fix sync"}, Updated: now}
	ss := []*Session{noise, lag, mail}
	e := NewEngine(ss)

	// keyword-only: "computer" hits only the noise session
	if r := e.Search("computer lag", now); len(r) != 2 || r[0] != noise {
		t.Fatalf("keyword = %v", titles(r))
	}
	r, byMeaning := e.Hybrid("computer lag", now, fakeSem(ss))
	if r[0] != lag {
		t.Errorf("hybrid should put the meaning match first: %v", titles(r))
	}
	if len(byMeaning) != 0 {
		t.Errorf("lag matched by keyword too, got byMeaning %v", byMeaning)
	}

	// no keyword hit at all: found by meaning only, marked
	r, byMeaning = e.Hybrid("sluggish", now, fakeSem(ss))
	if len(r) != 1 || r[0] != lag || !byMeaning[lag] {
		t.Errorf("meaning only = %v %v", titles(r), byMeaning)
	}

	// unrelated meaning (cosine 0) is not appended
	if r, _ = e.Hybrid("kitty", now, fakeSem(ss)); len(r) != 0 {
		t.Errorf("kitty = %v", titles(r))
	}

	// nil semantic = keyword search
	if r, b := e.Hybrid("imap", now, nil); len(r) != 1 || r[0] != mail || b != nil {
		t.Errorf("nil sem = %v", titles(r))
	}
}

func titles(ss []*Session) []string {
	var out []string
	for _, s := range ss {
		out = append(out, s.Title)
	}
	return out
}

func TestLoadSemanticNoModel(t *testing.T) {
	sem, err := LoadSemantic("", filepath.Join(t.TempDir(), "none"), "", []*Session{{Title: "x"}})
	if sem != nil || err != nil {
		t.Fatalf("missing model: %v %v", sem, err)
	}
	sem.Close() // nil-safe
}

func TestEmbedTextOrder(t *testing.T) {
	s := &Session{Title: "T", Prompts: []string{strings.Repeat("p", 5000)}}
	s.mem = &Mem{Summaries: []MemSummary{{Request: "REQ", Completed: "DONE"}}, Obs: []MemObs{{Title: "OBS"}}}
	got := embedText(s)
	if !strings.HasPrefix(got, "T\nREQ\nDONE\n\nOBS\n") || len([]rune(got)) > embedChars {
		t.Errorf("embedText = %.40q… (%d runes)", got, len([]rune(got)))
	}
}
