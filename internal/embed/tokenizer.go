package embed

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"regexp"
	"sort"
	"strings"
	"unicode"
)

// Tokenizer is a HF "tokenizers" Unigram tokenizer (SentencePiece style),
// limited to what Model2Vec models use: a normalizer chain of Precompiled /
// Replace / Strip, a Metaspace pre-tokenizer and no special tokens.
type Tokenizer struct {
	norms    []func(string) string
	normRaw  json.RawMessage
	metaRepl string
	prepend  bool

	pieces   []string
	scores   []float64
	sorted   []int32 // piece ids sorted by piece bytes (prefix search)
	unkID    int
	minScore float64
}

type tokJSON struct {
	Normalizer   json.RawMessage `json:"normalizer"`
	PreTokenizer struct {
		Type          string `json:"type"`
		Replacement   string `json:"replacement"`
		PrependScheme string `json:"prepend_scheme"`
		Split         bool   `json:"split"`
	} `json:"pre_tokenizer"`
	Model struct {
		Type  string            `json:"type"`
		UnkID *int              `json:"unk_id"`
		Vocab []json.RawMessage `json:"vocab"`
	} `json:"model"`
}

type normJSON struct {
	Type        string          `json:"type"`
	Normalizers []normJSON      `json:"normalizers"`
	Charsmap    string          `json:"precompiled_charsmap"`
	Pattern     json.RawMessage `json:"pattern"`
	Content     string          `json:"content"`
	StripLeft   bool            `json:"strip_left"`
	StripRight  bool            `json:"strip_right"`
}

// whiteSpace is Unicode White_Space (what Rust regex \s means).
const whiteSpace = `[\t\n\v\f\r \x{85}\x{A0}\x{1680}\x{2000}-\x{200A}\x{2028}\x{2029}\x{202F}\x{205F}\x{3000}]`

func buildNorm(n normJSON, out *[]func(string) string) error {
	switch n.Type {
	case "Sequence":
		for _, c := range n.Normalizers {
			if err := buildNorm(c, out); err != nil {
				return err
			}
		}
	case "Precompiled":
		raw, err := base64.StdEncoding.DecodeString(n.Charsmap)
		if err != nil {
			return fmt.Errorf("precompiled_charsmap: %w", err)
		}
		cm, err := parseCharsmap(raw)
		if err != nil {
			return err
		}
		*out = append(*out, cm.normalize)
	case "Replace":
		var p struct {
			String *string
			Regex  *string
		}
		if err := json.Unmarshal(n.Pattern, &p); err != nil {
			return fmt.Errorf("replace pattern: %w", err)
		}
		content := n.Content
		switch {
		case p.String != nil:
			old := *p.String
			*out = append(*out, func(s string) string { return strings.ReplaceAll(s, old, content) })
		case p.Regex != nil:
			re, err := regexp.Compile(strings.ReplaceAll(*p.Regex, `\s`, whiteSpace))
			if err != nil {
				return fmt.Errorf("replace regex: %w", err)
			}
			lit := strings.ReplaceAll(content, "$", "$$")
			*out = append(*out, func(s string) string { return re.ReplaceAllString(s, lit) })
		default:
			return fmt.Errorf("replace: no pattern")
		}
	case "Strip":
		l, r := n.StripLeft, n.StripRight
		*out = append(*out, func(s string) string {
			if l {
				s = strings.TrimLeftFunc(s, unicode.IsSpace)
			}
			if r {
				s = strings.TrimRightFunc(s, unicode.IsSpace)
			}
			return s
		})
	default:
		return fmt.Errorf("unsupported normalizer %q", n.Type)
	}
	return nil
}

// LoadTokenizer reads a tokenizer.json, via a binary cache next to it
// (parsing 500k vocab entries from JSON is slow).
func LoadTokenizer(path string) (*Tokenizer, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if t, err := readCache(path+".cache", fi); err == nil {
		return t, nil
	}
	t, err := parseTokenizer(path)
	if err != nil {
		return nil, err
	}
	_ = writeCache(path+".cache", fi, t) // best effort
	return t, nil
}

func parseTokenizer(path string) (*Tokenizer, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var tj tokJSON
	if err := json.Unmarshal(data, &tj); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if tj.Model.Type != "Unigram" {
		return nil, fmt.Errorf("%s: model type %q, want Unigram", path, tj.Model.Type)
	}
	if tj.Model.UnkID == nil {
		return nil, fmt.Errorf("%s: no unk_id", path)
	}
	t := &Tokenizer{unkID: *tj.Model.UnkID}
	if err := t.setNormalizer(tj.Normalizer); err != nil {
		return nil, err
	}
	pt := tj.PreTokenizer
	if pt.Type != "Metaspace" || pt.Split {
		return nil, fmt.Errorf("unsupported pre_tokenizer %s (split=%v)", pt.Type, pt.Split)
	}
	t.metaRepl = pt.Replacement
	t.prepend = pt.PrependScheme == "always" || pt.PrependScheme == "first"

	t.pieces = make([]string, len(tj.Model.Vocab))
	t.scores = make([]float64, len(tj.Model.Vocab))
	t.minScore = math.Inf(1)
	for i, raw := range tj.Model.Vocab {
		var pair []any
		if err := json.Unmarshal(raw, &pair); err != nil || len(pair) != 2 {
			return nil, fmt.Errorf("vocab entry %d: bad format", i)
		}
		p, ok1 := pair[0].(string)
		sc, ok2 := pair[1].(float64)
		if !ok1 || !ok2 {
			return nil, fmt.Errorf("vocab entry %d: bad format", i)
		}
		t.pieces[i], t.scores[i] = p, sc
		t.minScore = min(t.minScore, sc)
	}
	t.sorted = make([]int32, len(t.pieces))
	for i := range t.sorted {
		t.sorted[i] = int32(i)
	}
	sort.Slice(t.sorted, func(a, b int) bool { return t.pieces[t.sorted[a]] < t.pieces[t.sorted[b]] })
	return t, nil
}

func (t *Tokenizer) setNormalizer(raw json.RawMessage) error {
	t.normRaw = raw
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var n normJSON
	if err := json.Unmarshal(raw, &n); err != nil {
		return fmt.Errorf("normalizer: %w", err)
	}
	return buildNorm(n, &t.norms)
}

// Normalize applies the normalizer chain and the Metaspace pre-tokenizer.
func (t *Tokenizer) Normalize(s string) string {
	for _, f := range t.norms {
		s = f(s)
	}
	if s == "" {
		return ""
	}
	s = strings.ReplaceAll(s, " ", t.metaRepl)
	if t.prepend && !strings.HasPrefix(s, t.metaRepl) {
		s = t.metaRepl + s
	}
	return s
}

// prefixes calls fn(id, length) for every vocab piece that is a prefix of
// s, shortest first.
func (t *Tokenizer) prefixes(s string, fn func(id int32, n int)) {
	lo, hi := 0, len(t.sorted)
	for k := 1; k <= len(s) && lo < hi; k++ {
		c := s[k-1]
		// within [lo,hi) all pieces share s[:k-1]; pieces equal to it
		// (length k-1) sort first, then by byte k-1.
		lo = lo + sort.Search(hi-lo, func(i int) bool {
			p := t.pieces[t.sorted[lo+i]]
			return len(p) >= k && p[k-1] >= c
		})
		hi = lo + sort.Search(hi-lo, func(i int) bool {
			p := t.pieces[t.sorted[lo+i]]
			return p[k-1] > c
		})
		if lo < hi && len(t.pieces[t.sorted[lo]]) == k {
			fn(t.sorted[lo], k)
		}
	}
}

const unkPenalty = 10.0

// Encode returns token ids (Viterbi best segmentation), unknown pieces as
// unkID.
func (t *Tokenizer) Encode(text string) []int {
	s := t.Normalize(text)
	if s == "" {
		return nil
	}
	type node struct {
		score float64
		start int // -1 = unreached
		id    int
	}
	best := make([]node, len(s)+1)
	for i := range best {
		best[i].start = -1
	}
	unk := t.minScore - unkPenalty
	for pos := 0; pos < len(s); {
		base := best[pos].score
		mblen := charLen(s[pos:])
		single := false
		t.prefixes(s[pos:], func(id int32, n int) {
			nd := &best[pos+n]
			if sc := base + t.scores[id]; nd.start < 0 || sc > nd.score {
				*nd = node{score: sc, start: pos, id: int(id)}
			}
			if n == mblen {
				single = true
			}
		})
		if !single {
			nd := &best[pos+mblen]
			if sc := base + unk; nd.start < 0 || sc > nd.score {
				*nd = node{score: sc, start: pos, id: t.unkID}
			}
		}
		pos += mblen
	}
	var ids []int
	for end := len(s); end > 0; {
		nd := best[end]
		if nd.start < 0 { // cannot happen: every char has a path
			break
		}
		ids = append(ids, nd.id)
		end = nd.start
	}
	for i, j := 0, len(ids)-1; i < j; i, j = i+1, j-1 {
		ids[i], ids[j] = ids[j], ids[i]
	}
	// HF fuses runs of unknowns into one token.
	out := ids[:0]
	for _, id := range ids {
		if id == t.unkID && len(out) > 0 && out[len(out)-1] == t.unkID {
			continue
		}
		out = append(out, id)
	}
	return out
}

// Piece returns the vocab string for id.
func (t *Tokenizer) Piece(id int) string { return t.pieces[id] }

func charLen(s string) int {
	c := s[0]
	switch {
	case c < 0x80:
		return 1
	case c < 0xE0:
		return min(2, len(s))
	case c < 0xF0:
		return min(3, len(s))
	default:
		return min(4, len(s))
	}
}
