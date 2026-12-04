package embed

import (
	"bufio"
	"encoding/json"
	"os"
	"slices"
	"testing"
	"time"
)

// Local-only parity check over a corpus of reference tokenizations
// (MAILSYNC_M2V_CORPUS=file.jsonl of {"text","ids"}). Prints no text.
func TestCorpusParity(t *testing.T) {
	dir, path := os.Getenv("MAILSYNC_M2V_DIR"), os.Getenv("MAILSYNC_M2V_CORPUS")
	if dir == "" || path == "" {
		t.Skip("MAILSYNC_M2V_DIR / MAILSYNC_M2V_CORPUS not set")
	}
	m, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<24)
	var n, bad int
	var dur time.Duration
	for sc.Scan() {
		var c struct {
			Text string `json:"text"`
			IDs  []int  `json:"ids"`
		}
		if err := json.Unmarshal(sc.Bytes(), &c); err != nil {
			t.Fatal(err)
		}
		t0 := time.Now()
		ids := m.Tok.Encode(c.Text)
		dur += time.Since(t0)
		if !slices.Equal(ids, c.IDs) && !(len(ids) == 0 && len(c.IDs) == 0) {
			if bad < 5 {
				i := 0
				for i < min(len(ids), len(c.IDs)) && ids[i] == c.IDs[i] {
					i++
				}
				t.Errorf("line %d: differs at token %d of %d/%d", n+1, i, len(ids), len(c.IDs))
			}
			bad++
		}
		n++
	}
	t.Logf("%d texts, %d mismatches, %v per text", n, bad, dur/time.Duration(max(n, 1)))
}
