package main

import (
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
)

// fakeEmbedd serves /v1/version and /v1/embed on a unix socket; *ver is the
// version it reports, calls counts embedded texts.
func fakeEmbedd(t *testing.T, ver *atomic.Value, calls *atomic.Int64) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "csess") // short: unix socket path limit
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "e.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/version", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]string{"version": ver.Load().(string)})
	})
	mux.HandleFunc("POST /v1/embed", func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Texts []string }
		json.NewDecoder(r.Body).Decode(&req)
		calls.Add(int64(len(req.Texts)))
		vs := make([][]float32, len(req.Texts))
		for i := range vs {
			vs[i] = []float32{1, 0}
		}
		json.NewEncoder(w).Encode(map[string]any{"version": ver.Load(), "vectors": vs})
	})
	srv := &http.Server{Handler: mux}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return sock
}

func TestSemanticViaEmbedd(t *testing.T) {
	var ver atomic.Value
	ver.Store("m@1")
	var calls atomic.Int64
	sock := fakeEmbedd(t, &ver, &calls)
	cache := filepath.Join(t.TempDir(), "vecs.gob")
	ss := []*Session{{Title: "a"}, {Title: "b"}}
	noModel := filepath.Join(t.TempDir(), "none")

	sem, err := LoadSemantic(sock, noModel, cache, ss)
	if err != nil || sem == nil || sem.backend != "m@1" || calls.Load() != 2 || sem.fresh != 2 {
		t.Fatalf("first load: sem=%v err=%v calls=%d", sem, err, calls.Load())
	}
	if q := sem.query("x"); len(q) != 2 || calls.Load() != 3 {
		t.Fatalf("query = %v calls=%d", q, calls.Load())
	}

	// same version: served from cache
	calls.Store(0)
	if sem, _ = LoadSemantic(sock, noModel, cache, ss); sem == nil || calls.Load() != 0 || sem.fresh != 0 {
		t.Fatalf("cached load embedded %d texts", calls.Load())
	}
	// vocab edited -> new version -> everything re-embedded
	ver.Store("m@1+vocab2")
	if sem, _ = LoadSemantic(sock, noModel, cache, ss); sem == nil || sem.backend != "m@1+vocab2" || calls.Load() != 2 {
		t.Fatalf("new version: embedded %d texts", calls.Load())
	}
	// service down and no model: semantic off, no error
	if sem, err := LoadSemantic(filepath.Join(t.TempDir(), "gone.sock"), noModel, cache, ss); sem != nil || err != nil {
		t.Fatalf("down: %v %v", sem, err)
	}
}
