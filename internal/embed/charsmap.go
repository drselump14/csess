package embed

import (
	"encoding/binary"
	"fmt"
	"strings"

	"github.com/rivo/uniseg"
)

// charsmap is SentencePiece's "precompiled" normalizer (NFKC-like): a
// darts-clone double-array trie from UTF-8 sequences to offsets in a blob
// of NUL-terminated replacement strings. Behavior mirrors the Rust
// spm_precompiled crate used by HF tokenizers, grapheme quirks included.
type charsmap struct {
	units      []uint32
	normalized []byte
}

func parseCharsmap(b []byte) (*charsmap, error) {
	if len(b) < 4 {
		return nil, fmt.Errorf("charsmap: too short")
	}
	n := int(binary.LittleEndian.Uint32(b))
	if n%4 != 0 || 4+n > len(b) {
		return nil, fmt.Errorf("charsmap: bad trie size %d", n)
	}
	units := make([]uint32, n/4)
	for i := range units {
		units[i] = binary.LittleEndian.Uint32(b[4+4*i:])
	}
	return &charsmap{units: units, normalized: b[4+n:]}, nil
}

func unitHasLeaf(u uint32) bool  { return (u>>8)&1 == 1 }
func unitValue(u uint32) uint32  { return u & (1<<31 - 1) }
func unitLabel(u uint32) uint32  { return u & (1<<31 | 0xFF) }
func unitOffset(u uint32) uint32 { return (u >> 10) << ((u & (1 << 9)) >> 6) }

// firstPrefix returns the value of the shortest key that is a prefix of s.
func (c *charsmap) firstPrefix(s string) (uint32, bool) {
	pos := uint32(0)
	u := c.units[pos]
	pos ^= unitOffset(u)
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if ch == 0 {
			break
		}
		pos ^= uint32(ch)
		if int(pos) >= len(c.units) {
			return 0, false
		}
		u = c.units[pos]
		if unitLabel(u) != uint32(ch) {
			return 0, false
		}
		pos ^= unitOffset(u)
		if unitHasLeaf(u) {
			return unitValue(c.units[pos]), true
		}
	}
	return 0, false
}

func (c *charsmap) transform(chunk string) (string, bool) {
	v, ok := c.firstPrefix(chunk)
	if !ok || int(v) >= len(c.normalized) {
		return "", false
	}
	end := int(v)
	for end < len(c.normalized) && c.normalized[end] != 0 {
		end++
	}
	return string(c.normalized[v:end]), true
}

func (c *charsmap) normalize(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	g := uniseg.NewGraphemes(s)
	for g.Next() {
		gr := g.Str()
		if len(gr) < 6 {
			if t, ok := c.transform(gr); ok {
				b.WriteString(t)
				continue
			}
		}
		for _, r := range gr {
			part := string(r)
			if t, ok := c.transform(part); ok {
				b.WriteString(t)
			} else {
				b.WriteString(part)
			}
		}
	}
	return b.String()
}
