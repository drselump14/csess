package main

import (
	"math"
	"math/bits"
	"path/filepath"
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
//
// The documents are passages, not whole sessions: per session one "meta"
// unit (title, dir, claude-mem notes) and one unit per exchange (prompt,
// Claude's reply, files and commands). A session scores by its best unit,
// so words that occur together in one exchange beat the same words spread
// over a long session, and long sessions aren't favoured for their length.
type Engine struct {
	docs  []*Session
	units []unit
	dl    []float64 // per unit
	avgdl float64
	post  map[string][]posting // term → units
	vocab []string             // sorted, for prefix and typo expansion

	phrases map[string][]posting // quoted text → units, as looked up so far

	lastTurn map[Row]int // Rows' best exchange per row (1-based, 0 = meta)
	perfect  int         // how many of Rows' last result lead as perfect hits
}

type unit struct{ sess, turn int } // turn 0 = the meta unit

type posting struct {
	doc int // unit index
	tf  float64
}

const (
	bm25K1 = 1.2
	bm25B  = 0.75

	wTitle   = 3.0
	wMeta    = 1.5 // dir, branch, profile, id
	wPrompt  = 1.0
	wReply   = 0.6 // Claude's replies: where answers live, but wordy
	wTool    = 0.8 // files Claude read/edited, commands it ran
	wMemSum  = 1.5 // claude-mem summaries (request, learned, completed, ...)
	wMemObs  = 1.0 // claude-mem observation titles
	wMemFact = 0.5 // claude-mem observation facts
	wPair    = 1.0 // two query words next to each other, as typed (identifiers, phrases)

	fPrefix = 0.7 // score factor for prefix matches ("auth" → "authentication")
	fTypo   = 0.4 // one edit away, terms of 5+ runes

	// A session's score is its best unit plus a little for its other
	// matching units, at most sumCap of the best.
	fOther = 0.15
	sumCap = 0.5
)

// NewEngine indexes ss (newest first, as Scan returns them).
func NewEngine(ss []*Session) *Engine { return buildEngine(ss, ss) }

// snapshot copies the sessions (shallowly: their strings, slices and mem
// are never changed in place, only replaced), so a background goroutine can
// read the copies while the UI renames or attaches claude-mem data.
func snapshot(ss []*Session) []*Session {
	out := make([]*Session, len(ss))
	for i, s := range ss {
		c := *s
		out[i] = &c
	}
	return out
}

// buildEngine indexes the text of src[i] as session docs[i] (src may be a
// snapshot of docs).
func buildEngine(docs, src []*Session) *Engine {
	e := &Engine{docs: docs, post: map[string][]posting{}}
	// Tokenizing is most of the work (MBs of replies): sessions in parallel.
	tfs := make([][]map[string]*float64, len(src))
	var wg sync.WaitGroup
	next := make(chan int)
	for range min(runtime.GOMAXPROCS(0), max(1, len(src))) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range next {
				tfs[i] = unitTFs(src[i])
			}
		}()
	}
	for i := range src {
		next <- i
	}
	close(next)
	wg.Wait()

	var total float64
	for si, us := range tfs {
		for turn, tf := range us {
			if tf == nil {
				continue
			}
			u := len(e.units)
			e.units = append(e.units, unit{si, turn})
			var dl float64
			for t, v := range tf {
				e.post[t] = append(e.post[t], posting{u, *v})
				dl += *v
			}
			e.dl = append(e.dl, dl)
			total += dl
		}
	}
	if len(e.units) > 0 {
		e.avgdl = total / float64(len(e.units))
	}
	e.vocab = make([]string, 0, len(e.post))
	for t := range e.post {
		e.vocab = append(e.vocab, t)
	}
	sort.Strings(e.vocab)
	return e
}

// unitTFs is a session's weighted term frequencies per unit: [0] the meta
// unit, [i] exchange i (nil when it has no words). Values are pointers so a repeated token is a map
// lookup on its bytes, with no string allocated.
func unitTFs(s *Session) []map[string]*float64 {
	out := make([]map[string]*float64, 1+len(s.Prompts))
	var tf map[string]*float64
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
	tf = map[string]*float64{}
	add(s.Title, wTitle)
	add(strings.Join([]string{shortPath(s.CWD), shortPath(s.LastCWD), s.Branch, s.Profile, s.ID}, " "), wMeta)
	if s.mem != nil {
		add(s.mem.summaryText(), wMemSum)
		add(s.mem.obsTitles(), wMemObs)
		add(s.mem.obsFacts(), wMemFact)
	}
	out[0] = tf
	for i, p := range s.Prompts {
		tf = map[string]*float64{}
		add(p, wPrompt)
		if i < len(s.Replies) {
			add(s.Replies[i], wReply)
		}
		if i < len(s.Tools) {
			for _, line := range strings.Split(s.Tools[i], "\n") {
				add(line, wTool)
			}
		}
		if len(tf) > 0 {
			out[i+1] = tf
		}
	}
	return out
}

// unitTexts is the text of unit u, field by field, with its weights.
func (e *Engine) unitTexts(u unit, f func(text string, w float64)) {
	s := e.docs[u.sess]
	if u.turn == 0 {
		f(s.Title, wTitle)
		if s.mem != nil {
			f(s.mem.summaryText(), wMemSum)
			f(s.mem.obsTitles(), wMemObs)
		}
		return
	}
	i := u.turn - 1
	f(s.Prompts[i], wPrompt)
	if i < len(s.Replies) {
		f(s.Replies[i], wReply)
	}
	if i < len(s.Tools) {
		f(s.Tools[i], wTool)
	}
}

// pairCands is how many top units are checked for query words typed next
// to each other; checking at query time is cheaper than indexing every
// word pair (that made 900k terms and a 1 s build).
const pairCands = 150

// pairBonus adds, to the best units, a score for each pair of adjacent
// query words found adjacent in their text (an identifier such as
// OLLAMA_NUM_PARALLEL, or a phrase).
func (e *Engine) pairBonus(terms []string, uScore map[int]float64, idf func(string) float64) {
	type pr struct{ a, b string }
	var pairs []pr
	for i := 0; i+1 < len(terms); i++ {
		pairs = append(pairs, pr{terms[i], terms[i+1]})
	}
	if len(pairs) == 0 {
		return
	}
	us := make([]int, 0, len(uScore))
	for u := range uScore {
		us = append(us, u)
	}
	sort.Slice(us, func(a, b int) bool { return uScore[us[a]] > uScore[us[b]] })
	for _, u := range us[:min(len(us), pairCands)] {
		var tf float64
		e.unitTexts(e.units[u], func(text string, w float64) {
			prev := ""
			scanTokens(text, func(tok []byte, _, _ int) {
				t := string(tok)
				for _, p := range pairs {
					if prev == p.a && t == p.b {
						tf += w
					}
				}
				prev = t
			})
		})
		if tf > 0 {
			bonus := 0.0
			for _, p := range pairs {
				bonus += (idf(p.a) + idf(p.b)) / 2
			}
			uScore[u] += wPair * bonus / float64(len(pairs)) * tf * (bm25K1 + 1) / (tf + bm25K1)
		}
	}
}

// Search ranks sessions for query by keywords only. Empty query (after time
// words are removed) returns sessions in their original order, date-filtered.
func (e *Engine) Search(query string, now time.Time) []*Session {
	out, _ := e.Hybrid(query, now, nil)
	return out
}

// BestTurn is the exchange (1-based; 0 = title/notes) that made r match
// the last query.
func (e *Engine) BestTurn(r Row) int {
	if e == nil {
		return 0
	}
	return e.lastTurn[r]
}

// Semantic tuning (as in mailsync): a session found only by meaning needs a
// cosine of at least semMin and within semBand of the best one, so a shared
// generic word doesn't flood the list.
const (
	semMin    = 0.45
	semBand   = 0.15
	semExtras = 30   // most meaning-only rows appended
	rrfK      = 10.0 // small: a few hundred sessions, top ranks should dominate
	semWeight = 2.0  // meaning outweighs fuzzy keyword hits in the fusion
	semTie    = 0.2  // at most this much boost from meaning for exact hits
	maxTopics = 3    // most rows (topics) one session gets in the results
)

// Hybrid is Rows reduced to sessions (each once, at its best row).
func (e *Engine) Hybrid(query string, now time.Time, sem *Semantic) (out []*Session, byMeaning map[*Session]bool) {
	rows, bm := e.Rows(query, now, sem)
	seen := map[*Session]bool{}
	for _, r := range rows {
		if !seen[r.S] {
			seen[r.S] = true
			out = append(out, r.S)
		}
	}
	if bm != nil {
		byMeaning = map[*Session]bool{}
		for r := range bm {
			byMeaning[r.S] = true
		}
	}
	return out, byMeaning
}

// Rows ranks the topics of sessions (a session without topics is one row)
// for query, by keywords and (sem non-nil) meaning:
//
//  1. Rows whose name, folder and one exchange together hold every query
//     word come first: more words in the name first, then in the folder,
//     then keyword score, which closeness in meaning only nudges (as
//     mailsync learned: meaning must not bury an exact hit).
//  2. Then rows matching some of the words, and close meaning matches, by
//     reciprocal rank fusion of the keyword and meaning rankings.
//
// A session's title and notes (its meta unit) count toward its best topic.
// Quoted text in the query must occur in a row as typed (see phrase); rows
// found only by meaning are then left out.
//
// An empty query (after time words) lists whole sessions in their order.
// Rows found only by meaning are also returned in byMeaning.
func (e *Engine) Rows(query string, now time.Time, sem *Semantic) (out []Row, byMeaning map[Row]bool) {
	e.lastTurn, e.perfect = map[Row]int{}, 0
	quoted, unquoted := splitPhrases(query)
	words, from, to := parseQuery(unquoted, now)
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
	if len(quoted)+len(words) == 0 {
		for _, s := range e.docs {
			if inRange(s) {
				out = append(out, Row{s, -1})
			}
		}
		return out, nil
	}
	// quoted text first, so the cap never drops a requirement for a word
	quoted = quoted[:min(len(quoted), 64)]
	words = words[:min(len(words), 64-len(quoted))]
	must := uint64(1)<<len(quoted) - 1
	var terms []string
	for _, p := range quoted {
		terms = append(terms, p.text)
	}
	terms = append(terms, words...)

	n := float64(len(e.units))
	idf := func(df int) float64 { return math.Log(1 + (n-float64(df)+0.5)/(float64(df)+0.5)) }
	bm := func(p posting) float64 {
		return p.tf * (bm25K1 + 1) / (p.tf + bm25K1*(1-bm25B+bm25B*e.dl[p.doc]/e.avgdl))
	}
	uScore := map[int]float64{}
	uHit := map[int]uint64{}
	exps := make([]map[string]float64, len(terms))
	for qi, qt := range terms {
		best := map[int]float64{} // best expansion per unit, so variants don't stack
		if qi < len(quoted) {
			ps := e.phrasePostings(quoted[qi])
			w := idf(len(ps))
			for _, p := range ps {
				uScore[p.doc] += w * bm(p)
				uHit[p.doc] |= 1 << qi
			}
			continue
		}
		exps[qi] = e.expand(qt)
		for term, f := range exps[qi] {
			ps := e.post[term]
			w := f * idf(len(ps))
			for _, p := range ps {
				if s := w * bm(p); s > best[p.doc] {
					best[p.doc] = s
				}
			}
		}
		for u, s := range best {
			uScore[u] += s
			uHit[u] |= 1 << qi
		}
	}
	e.pairBonus(words, uScore, func(t string) float64 { return idf(len(e.post[t])) })

	type agg struct {
		best, sum float64
		turn      int
		hit       uint64
		full      bool
		masks     []uint64 // query words held by each matching unit
	}
	rowAgg := map[Row]*agg{}
	addTo := func(r Row, v float64, hit uint64, turn int, full bool) {
		a := rowAgg[r]
		if a == nil {
			a = &agg{}
			rowAgg[r] = a
		}
		a.sum += v
		a.hit |= hit
		a.masks = append(a.masks, hit)
		if v > a.best {
			a.best, a.turn = v, turn
		}
		a.full = a.full || full
	}
	metas := map[*Session][]int{} // meta units, folded in below
	for u, sc := range uScore {
		un := e.units[u]
		s := e.docs[un.sess]
		if un.turn == 0 && len(s.topics) > 0 {
			metas[s] = append(metas[s], u)
			continue
		}
		cov := float64(bits.OnesCount64(uHit[u])) / float64(len(terms))
		addTo(Row{s, s.topicOf(un.turn)}, sc*cov*cov, uHit[u], un.turn, cov == 1)
	}
	for s, us := range metas {
		// a multi-topic session's title/notes go to its best topic, or
		// stand as the whole session when no topic matched
		var into Row
		found := false
		for t := range s.topics {
			if a := rowAgg[Row{s, t}]; a != nil && (!found || a.best > rowAgg[into].best) {
				into, found = Row{s, t}, true
			}
		}
		if !found {
			into = Row{s, -1}
		}
		for _, u := range us {
			cov := float64(bits.OnesCount64(uHit[u])) / float64(len(terms))
			v := uScore[u] * cov * cov
			if found { // supporting evidence, not the topic's own text
				a := rowAgg[into]
				a.sum += v
				a.hit |= uHit[u]
				a.masks = append(a.masks, uHit[u])
				continue
			}
			addTo(into, v, uHit[u], 0, cov == 1)
		}
	}

	// the row's name and folder: words found there rank it first (name,
	// then folder, then content), and they count toward a perfect hit
	// together with one exchange, so "csess topics bazzite" finds the
	// exchange about topics and bazzite in the csess folder
	all := uint64(1)<<len(terms) - 1
	bitsOf := func(text string) (b uint64) {
		for i, p := range quoted {
			if len(p.find(text)) > 0 {
				b |= 1 << i
			}
		}
		scanTokens(text, func(tok []byte, _, _ int) {
			t := string(tok)
			for i, qt := range terms {
				if i >= len(quoted) && b>>i&1 == 0 {
					if _, ok := exps[i][t]; ok || t == qt || len(qt) >= 3 && strings.HasPrefix(t, qt) {
						b |= 1 << i
					}
				}
			}
		})
		return b
	}
	type fields struct{ name, dir uint64 }
	fh := map[Row]fields{}
	for _, s := range e.docs {
		dir := bitsOf(folderName(s.CWD))
		if s.Moved() {
			dir |= bitsOf(folderName(s.LastCWD))
		}
		sessName := uint64(0)
		if s.Named || len(s.topics) == 0 {
			sessName = bitsOf(s.Title) // a /rename title names every topic
		}
		rows := []Row{{s, -1}}
		for t := range s.topics {
			rows = append(rows, Row{s, t})
		}
		if len(s.topics) > 0 {
			rows = rows[1:]
			if rowAgg[Row{s, -1}] != nil {
				rows = append(rows, Row{s, -1})
			}
		}
		for _, r := range rows {
			name := sessName | bitsOf(r.Title())
			if rowAgg[r] == nil {
				if name == 0 {
					continue
				}
				rowAgg[r] = &agg{} // named after the query, its text aside
			}
			fh[r] = fields{name, dir}
		}
	}

	need := (len(terms) + 1) / 2
	type ranked struct {
		r         Row
		score     float64
		full      bool
		name, dir int
	}
	var rs []ranked
	for r, a := range rowAgg {
		f := fh[r]
		held := a.hit | f.name | f.dir
		if held&must != must || bits.OnesCount64(held) < need || !inRange(r.S) {
			continue
		}
		full := a.full || f.name|f.dir == all
		for _, m := range a.masks {
			full = full || m|f.name|f.dir == all
		}
		sc := a.best + min(fOther*(a.sum-a.best), sumCap*a.best)
		age := now.Sub(r.S.Updated).Hours() / 24
		sc *= 1 + 0.3*math.Exp(-max(age, 0)/30)
		rs = append(rs, ranked{r, sc, full, bits.OnesCount64(f.name), bits.OnesCount64(f.dir &^ f.name)})
		e.lastTurn[r] = a.turn
	}
	sort.Slice(rs, func(a, b int) bool {
		if rs[a].score != rs[b].score {
			return rs[a].score > rs[b].score
		}
		return rs[a].r.S.Updated.After(rs[b].r.S.Updated)
	})

	// meaning: every row's closest exchange (or summary) to the query
	var qv []float32
	if sem != nil {
		qv = sem.query(strings.Join(terms, " "))
	}
	type simil struct {
		r    Row
		cos  float32
		turn int
	}
	var sims []simil
	if qv != nil {
		for _, s := range e.docs {
			if !inRange(s) {
				continue
			}
			for _, x := range sem.rowsBest(s, qv) {
				sims = append(sims, simil{Row{s, x.topic}, x.cos, x.turn})
			}
		}
		sort.SliceStable(sims, func(a, b int) bool { return sims[a].cos > sims[b].cos })
	}
	semRank := make(map[Row]int, len(sims))
	semCos := make(map[Row]float32, len(sims))
	for i, x := range sims {
		semRank[x.r], semCos[x.r] = i, x.cos
	}

	// 1. every word in the name, folder and one exchange together: more
	// words in the name first, then in the folder, then keyword order
	// nudged by meaning
	var exact, partial []ranked
	for _, r := range rs {
		if r.full {
			exact = append(exact, r)
		} else {
			partial = append(partial, r)
		}
	}
	if len(sims) > 0 {
		top := sims[0].cos
		for i := range exact {
			if c, ok := semCos[exact[i].r]; ok && top > semMin {
				exact[i].score *= 1 + semTie*float64(max(0, min(1, (c-semMin)/(top-semMin))))
			}
		}
	}
	sort.SliceStable(exact, func(a, b int) bool {
		x, y := exact[a], exact[b]
		if x.name != y.name {
			return x.name > y.name
		}
		if x.dir != y.dir {
			return x.dir > y.dir
		}
		return x.score > y.score
	})
	perSess := map[*Session]int{}
	emit := func(r Row) {
		if perSess[r.S] < maxTopics {
			perSess[r.S]++
			out = append(out, r)
		}
	}
	for _, r := range exact {
		emit(r.r)
	}
	e.perfect = len(out)
	if qv == nil {
		for _, r := range partial {
			emit(r.r)
		}
		return out, nil
	}

	// 2. partial keyword hits and close meaning matches, fused
	cand := make(map[Row]float64, len(partial))
	for i, r := range partial {
		cand[r.r] = 1 / (rrfK + float64(i))
	}
	inExact := make(map[Row]bool, len(exact))
	for _, r := range exact {
		inExact[r.r] = true
	}
	byMeaning = map[Row]bool{}
	if len(sims) > 0 && must == 0 {
		floor := max(float32(semMin), sims[0].cos-semBand)
		for _, x := range sims {
			if x.cos < floor || len(byMeaning) == semExtras {
				break
			}
			if _, kw := cand[x.r]; !kw && !inExact[x.r] {
				cand[x.r] = 0
				byMeaning[x.r] = true
				e.lastTurn[x.r] = x.turn
			}
		}
	}
	for r := range cand {
		if k, ok := semRank[r]; ok {
			cand[r] += semWeight / (rrfK + float64(k))
		}
	}
	rest := make([]Row, 0, len(cand))
	for r := range cand {
		rest = append(rest, r)
	}
	sort.Slice(rest, func(a, b int) bool {
		if cand[rest[a]] != cand[rest[b]] {
			return cand[rest[a]] > cand[rest[b]]
		}
		if !rest[a].S.Updated.Equal(rest[b].S.Updated) {
			return rest[a].S.Updated.After(rest[b].S.Updated)
		}
		return rest[a].Topic > rest[b].Topic
	})
	for _, r := range rest {
		emit(r)
	}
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

// folderName is the part of a session's dir that names it: the last two
// path elements ("my-project/csess"), not "Users" or "repos".
func folderName(cwd string) string {
	parent, base := filepath.Split(filepath.Clean(cwd))
	return filepath.Base(parent) + "/" + base
}

// Perfect is how many rows of the last Rows result are perfect hits
// (every query word in the name, folder and one exchange); they lead it.
func (e *Engine) Perfect() int { return e.perfect }
