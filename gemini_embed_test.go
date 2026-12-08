package main

import (
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestGeminiEmbedderBatchAndNormalize(t *testing.T) {
	var calls int
	var lastTask string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Header.Get("x-goog-api-key") != "test-key" {
			t.Errorf("missing api key header")
		}
		var body struct {
			Requests []struct {
				TaskType string `json:"taskType"`
			} `json:"requests"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if len(body.Requests) > geminiMaxBatchSize {
			t.Errorf("batch too large: %d", len(body.Requests))
		}
		lastTask = body.Requests[0].TaskType
		embs := make([]map[string]any, len(body.Requests))
		for i := range embs {
			embs[i] = map[string]any{"values": []float32{3, 4}}
		}
		json.NewEncoder(w).Encode(map[string]any{"embeddings": embs})
	}))
	defer srv.Close()

	g := newGeminiEmbedder("test-key")
	g.baseURL = srv.URL

	// Single query -> RETRIEVAL_QUERY + cached on second call
	qv, err := g.embedBatch([]string{"find auth bug"})
	if err != nil {
		t.Fatalf("query embed: %v", err)
	}
	if lastTask != "RETRIEVAL_QUERY" {
		t.Fatalf("taskType = %q, want RETRIEVAL_QUERY", lastTask)
	}
	if math.Abs(float64(qv[0][0])-0.6) > 1e-5 || math.Abs(float64(qv[0][1])-0.8) > 1e-5 {
		t.Fatalf("not normalized: %v", qv[0])
	}
	if _, err := g.embedBatch([]string{"find auth bug"}); err != nil {
		t.Fatalf("cached query: %v", err)
	}
	if calls != 1 {
		t.Fatalf("calls = %d, want 1 (cached)", calls)
	}

	// 105 docs -> split into 2 batches with RETRIEVAL_DOCUMENT
	docs := make([]string, 105)
	for i := range docs {
		docs[i] = "doc"
	}
	dvs, err := g.embedBatch(docs)
	if err != nil {
		t.Fatalf("doc embed: %v", err)
	}
	if len(dvs) != 105 || calls != 3 || lastTask != "RETRIEVAL_DOCUMENT" {
		t.Fatalf("got len=%d calls=%d task=%q", len(dvs), calls, lastTask)
	}
}
