package embed

import (
	"encoding/json"
	"math"
	"os"
	"slices"
	"testing"
	"time"
)

// Parity with the Python model2vec/tokenizers reference. Needs the model:
// MAILSYNC_M2V_DIR=/path/to/potion-multilingual-128M go test ./internal/embed
func TestParity(t *testing.T) {
	dir := os.Getenv("MAILSYNC_M2V_DIR")
	if dir == "" {
		t.Skip("MAILSYNC_M2V_DIR not set")
	}
	t0 := time.Now()
	m, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	t.Logf("load %v", time.Since(t0))
	data, err := os.ReadFile("testdata/fixtures.json")
	if err != nil {
		t.Fatal(err)
	}
	var fx struct {
		UnkID int `json:"unk_id"`
		Cases []struct {
			Text   string    `json:"text"`
			IDs    []int     `json:"ids"`
			Tokens []string  `json:"tokens"`
			Vec    []float64 `json:"vec"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(data, &fx); err != nil {
		t.Fatal(err)
	}
	for _, c := range fx.Cases {
		ids := m.Tok.Encode(c.Text)
		if !slices.Equal(ids, c.IDs) && !(len(ids) == 0 && len(c.IDs) == 0) {
			var got []string
			for _, id := range ids {
				got = append(got, m.Tok.Piece(id))
			}
			t.Errorf("%q:\n got  %q\n want %q\n norm %q", c.Text, got, c.Tokens, m.Tok.Normalize(c.Text))
			continue
		}
		v := m.Embed(c.Text)
		var maxd float64
		for i := range v {
			maxd = max(maxd, math.Abs(float64(v[i])-c.Vec[i]))
		}
		if maxd > 1e-5 {
			t.Errorf("%q: vector differs by %g", c.Text, maxd)
		}
	}
}
