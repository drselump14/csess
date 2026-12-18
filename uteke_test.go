package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestReadUteke(t *testing.T) {
	t0 := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/list" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer tok" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		var req struct {
			Tag   string `json:"tag"`
			Limit int    `json:"limit"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if req.Tag != "project:alpha" {
			w.Write([]byte("[]"))
			return
		}
		items := []utekeItem{
			{
				ID:        "sum-new",
				CreatedAt: t0.Add(20 * time.Minute).Format(time.RFC3339Nano),
				Tags:      []string{"claude-mem", "session-summary", "project:alpha"},
				Content:   "[alpha | session-summary]\nRequest: add uteke\nCompleted: added HTTP client\nNext steps: run tests",
			},
			{
				ID:        "sum-old",
				CreatedAt: t0.Add(5 * time.Minute).Format(time.RFC3339Nano),
				Tags:      []string{"claude-mem", "session-summary", "project:alpha"},
				Content:   "[alpha | session-summary]\nRequest: add uteke\nCompleted: started",
			},
			{
				ID:        "obs-1",
				CreatedAt: t0.Add(10 * time.Minute).Format(time.RFC3339Nano),
				Tags:      []string{"claude-mem", "observation", "project:alpha", "type:discovery"},
				Content:   "[alpha | discovery] Uteke uses POST /list\nHTTP JSON API\nFacts:\n- port 8767\n- bearer auth",
			},
			{
				ID:        "handoff-by-id",
				CreatedAt: t0.Add(2 * time.Hour).Format(time.RFC3339Nano),
				Tags:      []string{"session-handoff", "agent:agy", "project:alpha", "session:sess-b"},
				Content:   "[alpha | agy-session-handoff]\nReady to deploy\nVerified build",
			},
		}
		json.NewEncoder(w).Encode(items)
	}))
	defer srv.Close()

	a := &Session{ID: "sess-a", CWD: "/tmp/alpha", Started: t0, Updated: t0.Add(25 * time.Minute)}
	b := &Session{ID: "sess-b", CWD: "/tmp/alpha", Started: t0.Add(3 * time.Hour), Updated: t0.Add(3*time.Hour + 5*time.Minute)}
	c := &Session{ID: "sess-c", CWD: "/tmp/beta", Started: t0, Updated: t0.Add(10 * time.Minute)}

	ms, err := ReadUteke(UtekeConfig{BaseURL: srv.URL, Auth: "Bearer tok"}, []*Session{a, b, c})
	if err != nil {
		t.Fatalf("ReadUteke: %v", err)
	}
	if ms["sess-c"] != nil {
		t.Errorf("expected nil for beta, got %+v", ms["sess-c"])
	}
	ma := ms["sess-a"]
	if ma == nil || len(ma.Summaries) != 2 || len(ma.Obs) != 1 {
		t.Fatalf("sess-a = %+v", ma)
	}
	// Oldest first so Latest() picks sum-new's Completed while keeping sum-old's fields if needed
	if ma.Summaries[0].Completed != "started" || ma.Summaries[1].Completed != "added HTTP client" {
		t.Errorf("summaries order = %+v", ma.Summaries)
	}
	if l := ma.Latest(); l.Request != "add uteke" || l.Completed != "added HTTP client" || l.NextSteps != "run tests" {
		t.Errorf("Latest = %+v", l)
	}
	o := ma.Obs[0]
	if o.Type != "discovery" || o.Title != "Uteke uses POST /list" || o.Subtitle != "HTTP JSON API" || len(o.Facts) != 2 || o.Facts[0] != "port 8767" {
		t.Errorf("obs = %+v", o)
	}
	mb := ms["sess-b"]
	if mb == nil || len(mb.Obs) != 1 || mb.Obs[0].Type != "handoff" || mb.Obs[0].Title != "Ready to deploy" {
		t.Errorf("sess-b = %+v", mb)
	}
}

func TestReadUtekeEmptyOrError(t *testing.T) {
	s := &Session{ID: "x", CWD: "/tmp/alpha", Updated: time.Now()}
	if ms, err := ReadUteke(UtekeConfig{}, []*Session{s}); ms != nil || err != nil {
		t.Errorf("empty config: ms=%v err=%v", ms, err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer srv.Close()
	if _, err := ReadUteke(UtekeConfig{BaseURL: srv.URL}, []*Session{s}); err == nil {
		t.Errorf("expected error on 500")
	}
}
