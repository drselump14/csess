package main

import (
	"math"
	"math/bits"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

// Engine is a local BM25 search over loaded sessions. No network.
type Engine struct {
	docs  []*Session
	dl    []float64
	avgdl float64
	post  map[string][]posting
	vocab []string // sorted, for prefix and typo expansion
}

type posting struct {
	doc int
	tf  float64
}

const (
	bm25K1 = 1.2
	bm25B  = 0.75

	wTitle   = 3.0
	wMeta    = 1.5 // dir, branch, profile, id
	wPrompt  = 1.0
	wMemSum  = 1.5 // claude-mem summaries (request, learned, completed, ...)
	wMemObs  = 1.0 // claude-mem observation titles
	wMemFact = 0.5 // claude-mem observation facts

	fPrefix = 0.7 // score factor for prefix matches ("auth" → "authentication")
	fTypo   = 0.4 // one edit away, terms of 5+ runes
)

// NewEngine indexes ss (newest first, as Scan returns them).
func NewEngine(ss []*Session) *Engine {
	e := &Engine{docs: ss, dl: make([]float64, len(ss)), post: map[string][]posting{}}
	// Tokenizing is most of startup (MBs of prompts): do docs in parallel.
	tfs := make([]map[string]*float64, len(ss))
	var wg sync.WaitGroup
	next := make(chan int)
	for range min(runtime.GOMAXPROCS(0), max(1, len(ss))) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range next {
				tfs[i] = docTF(ss[i])
			}
		}()
	}
	for i := range ss {
		next <- i
	}
	close(next)
	wg.Wait()

	var total float64
	for i, tf := range tfs {
		for t, v := range tf {
			e.post[t] = append(e.post[t], posting{i, *v})
			e.dl[i] += *v
		}
		total += e.dl[i]
	}
	if len(ss) > 0 {
		e.avgdl = total / float64(len(ss))
	}
	e.vocab = make([]string, 0, len(e.post))
	for t := range e.post {
		e.vocab = append(e.vocab, t)
	}
	sort.Strings(e.vocab)
	return e
}

// docTF is a session's weighted term frequencies. Values are pointers so a
// repeated token is a map lookup on its bytes, with no string allocated.
func docTF(s *Session) map[string]*float64 {
	tf := map[string]*float64{}
	add := func(text string, w float64) {
		scanTokens(text, func(tok []byte, _, _ int) {
			if p, ok := tf[string(tok)]; ok {
				*p += w
				return
			}
			v := w
			tf[string(tok)] = &v
		})
	}
	add(s.Title, wTitle)
	add(strings.Join([]string{shortPath(s.CWD), s.Branch, s.Profile, s.ID}, " "), wMeta)
	for _, p := range s.Prompts {
		add(p, wPrompt)
	}
	if s.mem != nil {
		add(s.mem.summaryText(), wMemSum)
		add(s.mem.obsTitles(), wMemObs)
		add(s.mem.obsFacts(), wMemFact)
	}
	return tf
}

// Search ranks sessions for query by keywords only. Empty query (after time
// words are removed) returns sessions in their original order, date-filtered.
func (e *Engine) Search(query string, now time.Time) []*Session {
	out, _ := e.Hybrid(query, now, nil)
	return out
}

// Semantic tuning (as in mailsync): a session found only by meaning needs a
// cosine of at least semMin and within semBand of the best one, so a shared
// generic word doesn't flood the list.
const (
	semMin    = 0.45
	semBand   = 0.15
	semExtras = 30   // most meaning-only sessions appended
	rrfK      = 10.0 // small: a few hundred sessions, top ranks should dominate
	semWeight = 2.0  // meaning outweighs fuzzy keyword hits in the fusion
)

// Hybrid is Search plus meaning (sem may be nil = keywords only): keyword
// hits and close meaning matches, ranked by reciprocal rank fusion of the
// keyword and semantic rankings. Sessions found only by meaning are also
// returned in byMeaning.
func (e *Engine) Hybrid(query string, now time.Time, sem *Semantic) (out []*Session, byMeaning map[*Session]bool) {
	terms, from, to := parseQuery(query, now)
	inRange := func(s *Session) bool {
		if from.IsZero() {
			return true
		}
		start := s.Started
		if start.IsZero() {
			start = s.Updated
		}
		return !start.After(to) && !s.Updated.Before(from)
	}
	if len(terms) == 0 {
		for _, s := range e.docs {
			if inRange(s) {
				out = append(out, s)
			}
		}
		return out, nil
	}
	if len(terms) > 64 {
		terms = terms[:64]
	}

	n := float64(len(e.docs))
	scores := map[int]float64{}
	hit := map[int]uint64{}
	for qi, qt := range terms {
		best := map[int]float64{} // best expansion per doc, so variants don't stack
		for term, f := range e.expand(qt) {
			ps := e.post[term]
			idf := math.Log(1 + (n-float64(len(ps))+0.5)/(float64(len(ps))+0.5))
			for _, p := range ps {
				norm := p.tf + bm25K1*(1-bm25B+bm25B*e.dl[p.doc]/e.avgdl)
				if s := f * idf * p.tf * (bm25K1 + 1) / norm; s > best[p.doc] {
					best[p.doc] = s
				}
			}
		}
		for d, s := range best {
			scores[d] += s
			hit[d] |= 1 << qi
		}
	}

	need := (len(terms) + 1) / 2
	type ranked struct {
		s     *Session
		score float64
	}
	var rs []ranked
	for d, sc := range scores {
		s := e.docs[d]
		matched := bits.OnesCount64(hit[d])
		if matched < need || !inRange(s) {
			continue
		}
		cov := float64(matched) / float64(len(terms))
		age := now.Sub(s.Updated).Hours() / 24
		sc *= cov * cov * (1 + 0.3*math.Exp(-max(age, 0)/30))
		rs = append(rs, ranked{s, sc})
	}
	sort.Slice(rs, func(a, b int) bool {
		if rs[a].score != rs[b].score {
			return rs[a].score > rs[b].score
		}
		return rs[a].s.Updated.After(rs[b].s.Updated)
	})
	out = make([]*Session, len(rs))
	for i, r := range rs {
		out[i] = r.s
	}
	if sem == nil {
		return out, nil
	}
	qv := sem.query(strings.Join(terms, " "))
	if qv == nil {
		return out, nil
	}

	type simil struct {
		s   *Session
		cos float32
	}
	var sims []simil
	for _, s := range e.docs {
		if v := sem.vecs[s]; v != nil && inRange(s) {
			sims = append(sims, simil{s, dot(qv, v)})
		}
	}
	sort.SliceStable(sims, func(a, b int) bool { return sims[a].cos > sims[b].cos })
	semRank := make(map[*Session]int, len(sims))
	for i, x := range sims {
		semRank[x.s] = i
	}

	// Keyword matching is fuzzy (half the words, prefixes, typos), so a
	// keyword hit alone is weak evidence: rank keyword hits and close
	// meaning matches together by reciprocal rank fusion of both rankings.
	cand := make(map[*Session]float64, len(out))
	for i, s := range out {
		cand[s] = 1 / (rrfK + float64(i))
	}
	byMeaning = map[*Session]bool{}
	if len(sims) > 0 {
		floor := max(float32(semMin), sims[0].cos-semBand)
		for _, x := range sims {
			if x.cos < floor || len(byMeaning) == semExtras {
				break
			}
			if _, kw := cand[x.s]; !kw {
				cand[x.s] = 0
				byMeaning[x.s] = true
			}
		}
	}
	for s := range cand {
		if r, ok := semRank[s]; ok {
			cand[s] += semWeight / (rrfK + float64(r))
		}
	}
	out = out[:0]
	for s := range cand {
		out = append(out, s)
	}
	sort.Slice(out, func(a, b int) bool {
		if cand[out[a]] != cand[out[b]] {
			return cand[out[a]] > cand[out[b]]
		}
		return out[a].Updated.After(out[b].Updated)
	})
	return out, byMeaning
}

// expand maps a query term to indexed terms with a score factor.
func (e *Engine) expand(qt string) map[string]float64 {
	m := map[string]float64{}
	if _, ok := e.post[qt]; ok {
		m[qt] = 1
	}
	if isCJK([]rune(qt)[0]) {
		return m // bigrams: exact only
	}
	if len(qt) >= 2 {
		for i := sort.SearchStrings(e.vocab, qt); i < len(e.vocab) && strings.HasPrefix(e.vocab[i], qt); i++ {
			if e.vocab[i] != qt {
				m[e.vocab[i]] = fPrefix
			}
		}
	}
	if q := []rune(qt); len(q) >= 5 {
		for _, t := range e.vocab {
			if _, ok := m[t]; ok {
				continue
			}
			if r := []rune(t); abs(len(r)-len(q)) <= 1 && within1(q, r) {
				m[t] = fTypo
			}
		}
	}
	return m
}

func abs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

// within1 reports whether a and b are at most one edit (insert, delete,
// substitute, or adjacent swap) apart.
func within1(a, b []rune) bool {
	if len(a) > len(b) {
		a, b = b, a
	}
	i := 0
	for i < len(a) && a[i] == b[i] {
		i++
	}
	if i == len(a) {
		return len(b)-len(a) <= 1
	}
	if len(a) == len(b) {
		if string(a[i+1:]) == string(b[i+1:]) {
			return true
		}
		return i+1 < len(a) && a[i] == b[i+1] && a[i+1] == b[i] && string(a[i+2:]) == string(b[i+2:])
	}
	return string(a[i:]) == string(b[i+1:])
}

func isCJK(r rune) bool {
	// ー (prolonged sound) and 々 (repeat) are Common script but part of words.
	return r == 'ー' || r == '々' || unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul)
}

// tokenize lowercases text into word tokens; CJK runs become character
// bigrams since they have no spaces. Single latin letters are dropped.
func tokenize(text string) []string {
	var out []string
	for _, t := range tokenSpans(text) {
		out = append(out, t.t)
	}
	return out
}

// tokSpan is a token and its rune range [a, b) in the source text.
type tokSpan struct {
	t    string
	a, b int
}

// tokenSpans is tokenize keeping where each token came from, so a match can
// be shown in context.
func tokenSpans(text string) []tokSpan {
	var out []tokSpan
	scanTokens(text, func(tok []byte, a, b int) { out = append(out, tokSpan{string(tok), a, b}) })
	return out
}

// scanTokens calls emit for each token of text (lowercased, as bytes valid
// only during the call) with its rune range [a, b).
func scanTokens(text string, emit func(tok []byte, a, b int)) {
	var word, cjk []rune
	var buf []byte
	wStart, cStart := 0, 0
	emitRunes := func(rs []rune, a int) {
		buf = buf[:0]
		for _, r := range rs {
			buf = utf8.AppendRune(buf, r)
		}
		emit(buf, a, a+len(rs))
	}
	flushWord := func() {
		if len(word) >= 2 || (len(word) == 1 && unicode.IsDigit(word[0])) {
			emitRunes(word, wStart)
		}
		word = word[:0]
	}
	flushCJK := func() {
		switch {
		case len(cjk) == 1:
			emitRunes(cjk, cStart)
		case len(cjk) > 1:
			for i := 0; i+1 < len(cjk); i++ {
				emitRunes(cjk[i:i+2], cStart+i)
			}
		}
		cjk = cjk[:0]
	}
	i := 0
	for _, r := range text {
		switch {
		case r < utf8.RuneSelf && (r >= 'a' && r <= 'z' || r >= '0' && r <= '9'):
			flushCJK()
			if len(word) == 0 {
				wStart = i
			}
			word = append(word, r)
		case r < utf8.RuneSelf && r >= 'A' && r <= 'Z':
			flushCJK()
			if len(word) == 0 {
				wStart = i
			}
			word = append(word, r+'a'-'A')
		case r < utf8.RuneSelf:
			flushWord()
			flushCJK()
		case isCJK(r):
			flushWord()
			if len(cjk) == 0 {
				cStart = i
			}
			cjk = append(cjk, r)
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			flushCJK()
			if len(word) == 0 {
				wStart = i
			}
			word = append(word, unicode.ToLower(r))
		default:
			flushWord()
			flushCJK()
		}
		i++
	}
	flushWord()
	flushCJK()
}

var stopwords = map[string]bool{
	"the": true, "an": true, "to": true, "and": true, "of": true, "in": true, "for": true,
	"is": true, "it": true, "on": true, "with": true, "this": true, "that": true, "me": true,
	"my": true, "you": true, "be": true, "can": true, "do": true, "how": true, "what": true,
	"where": true, "was": true, "did": true, "we": true, "session": true, "about": true,
	"which": true, "when": true, "from": true, "some": true, "thing": true, "worked": true,
}

var (
	months = map[string]time.Month{
		"jan": 1, "january": 1, "feb": 2, "february": 2, "mar": 3, "march": 3, "apr": 4, "april": 4,
		"may": 5, "jun": 6, "june": 6, "jul": 7, "july": 7, "aug": 8, "august": 8,
		"sep": 9, "sept": 9, "september": 9, "oct": 10, "october": 10, "nov": 11, "november": 11,
		"dec": 12, "december": 12,
	}
	reAgo = regexp.MustCompile(`^(\d+)([dw])$`) // 3d, 2w
)

// parseQuery splits time words (today, yesterday, this/last week|month,
// month names, 3d, 2w) from search terms. from is zero when no time word.
func parseQuery(q string, now time.Time) (terms []string, from, to time.Time) {
	now = now.Local()
	sod := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	monday := sod.AddDate(0, 0, -((int(sod.Weekday()) + 6) % 7))
	som := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location())
	set := func(f, t time.Time) { from, to = f, t }

	words := strings.Fields(strings.ToLower(q))
	var rest []string
	for i := 0; i < len(words); i++ {
		w := words[i]
		next := ""
		if i+1 < len(words) {
			next = words[i+1]
		}
		switch {
		case w == "today":
			set(sod, now)
		case w == "yesterday":
			set(sod.AddDate(0, 0, -1), sod)
		case (w == "this" || w == "last") && (next == "week" || next == "month"):
			i++
			switch w + " " + next {
			case "this week":
				set(monday, now)
			case "last week":
				set(monday.AddDate(0, 0, -7), monday)
			case "this month":
				set(som, now)
			case "last month":
				set(som.AddDate(0, -1, 0), som)
			}
		case months[w] != 0:
			start := time.Date(now.Year(), months[w], 1, 0, 0, 0, 0, now.Location())
			if start.After(now) {
				start = start.AddDate(-1, 0, 0)
			}
			set(start, start.AddDate(0, 1, 0))
		case reAgo.MatchString(w):
			m := reAgo.FindStringSubmatch(w)
			k, _ := strconv.Atoi(m[1])
			if m[2] == "w" {
				k *= 7
			}
			set(sod.AddDate(0, 0, -k), now)
		default:
			rest = append(rest, w)
		}
	}

	all := tokenize(strings.Join(rest, " "))
	for _, t := range all {
		if !stopwords[t] {
			terms = append(terms, t)
		}
	}
	if len(terms) == 0 {
		terms = all // query was only stopwords: search them anyway
	}
	return terms, from, to
}
