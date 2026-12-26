package main

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// phrase is text the query had in double quotes. It matches as typed,
// punctuation included, but ignoring case and how whitespace is laid out,
// and only as whole words: "auth" isn't found in "authentication".
type phrase struct {
	text string // lowercased, whitespace collapsed
	re   *regexp.Regexp
}

// quoteFold maps the double quotes that macOS and IMEs type to plain ones.
var quoteFold = strings.NewReplacer("“", `"`, "”", `"`, "„", `"`, "＂", `"`)

// splitPhrases takes the quoted parts out of q. A quote not closed yet is
// left in rest, so its words match loosely while they are being typed.
func splitPhrases(q string) (ps []phrase, rest string) {
	parts := strings.Split(quoteFold.Replace(q), `"`)
	var out []string
	for i, part := range parts {
		if i%2 == 0 || i == len(parts)-1 {
			out = append(out, part)
			continue
		}
		words := strings.Fields(strings.ToLower(part))
		if len(words) == 0 {
			continue
		}
		p := phrase{text: strings.Join(words, " ")}
		for i, w := range words {
			words[i] = regexp.QuoteMeta(w)
		}
		p.re = regexp.MustCompile(`(?i)` + strings.Join(words, `\s+`))
		ps = append(ps, p)
	}
	return ps, strings.Join(out, " ")
}

// find returns the byte ranges of p in text.
func (p phrase) find(text string) (out [][2]int) {
	for at := 0; at < len(text); {
		m := p.re.FindStringIndex(text[at:])
		if m == nil {
			break
		}
		a, b := at+m[0], at+m[1]
		if insideWord(text, a) || insideWord(text, b) {
			_, n := utf8.DecodeRuneInString(text[a:])
			at = a + n
			continue
		}
		out = append(out, [2]int{a, b})
		at = b
	}
	return out
}

// insideWord reports whether byte offset i splits a word, by the same
// rules as scanTokens. CJK has no spaces, so it never does there.
func insideWord(text string, i int) bool {
	inWord := func(r rune) bool { return (unicode.IsLetter(r) || unicode.IsDigit(r)) && !isCJK(r) }
	l, _ := utf8.DecodeLastRuneInString(text[:i])
	r, _ := utf8.DecodeRuneInString(text[i:])
	return inWord(l) && inWord(r)
}

// phrasePostings is the units holding p. The index narrows them down by
// p's rarest token, then their text is checked.
func (e *Engine) phrasePostings(p phrase) []posting {
	if ps, ok := e.post[p.text]; ok && !isCJK([]rune(p.text)[0]) {
		return ps // a single word: the index has it already
	}
	if ps, ok := e.phrases[p.text]; ok {
		return ps
	}
	var cands []posting
	narrowed := false
	for _, t := range tokenize(p.text) {
		if r := []rune(t); len(r) == 1 && isCJK(r[0]) {
			continue // indexed only where it stands alone
		}
		if ps := e.post[t]; !narrowed || len(ps) < len(cands) {
			cands, narrowed = ps, true
		}
	}
	if !narrowed {
		for u := range e.units {
			cands = append(cands, posting{doc: u})
		}
	}
	var out []posting
	for _, c := range cands {
		var tf float64
		add := func(text string, w float64) {
			tf += w * float64(len(p.find(text)))
		}
		u := e.units[c.doc]
		e.unitTexts(u, add)
		if s := e.docs[u.sess]; u.turn == 0 {
			for _, f := range []string{shortPath(s.CWD), shortPath(s.LastCWD), s.Branch, s.Profile, s.ID} {
				add(f, wMeta)
			}
			if s.mem != nil {
				add(s.mem.obsFacts(), wMemFact)
			}
		}
		if tf > 0 {
			out = append(out, posting{c.doc, tf})
		}
	}
	if e.phrases == nil {
		e.phrases = map[string][]posting{}
	}
	e.phrases[p.text] = out
	return out
}
