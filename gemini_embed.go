package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

const (
	defaultGeminiOPRef      = "op://Private/gemini api key/credential"
	geminiKeychainService   = "csess-gemini-api-key"
	geminiKeychainAccount   = "gemini-api-key"
	geminiEmbedModel        = "gemini-embedding-001"
	geminiEmbedDim          = 768
	geminiMaxBatchSize      = 100
	defaultGeminiAPIBaseURL = "https://generativelanguage.googleapis.com/v1beta"
)

func readKeychainGeminiKey() string {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "security", "find-generic-password",
		"-s", geminiKeychainService, "-a", geminiKeychainAccount, "-w").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func storeKeychainGeminiKey(key string) {
	if key == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = exec.CommandContext(ctx, "security", "add-generic-password", "-U",
		"-s", geminiKeychainService, "-a", geminiKeychainAccount, "-w", key).Run()
}

// resolveGeminiKey checks GEMINI_API_KEY, then macOS Keychain Access, then
// 1Password CLI (`op read <opRef>`), caching the key into Keychain on success.
func resolveGeminiKey(opRef string) string {
	if k := strings.TrimSpace(os.Getenv("GEMINI_API_KEY")); k != "" {
		return k
	}
	if k := readKeychainGeminiKey(); k != "" {
		return k
	}
	if opRef == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "op", "read", opRef).Output()
	if err != nil {
		return ""
	}
	k := strings.TrimSpace(string(out))
	if k != "" {
		storeKeychainGeminiKey(k)
	}
	return k
}

type geminiEmbedder struct {
	apiKey  string
	baseURL string
	model   string
	dim     int
	hc      *http.Client

	mu     sync.Mutex
	qcache map[string][]float32
}

func newGeminiEmbedder(apiKey string) *geminiEmbedder {
	return &geminiEmbedder{
		apiKey:  apiKey,
		baseURL: defaultGeminiAPIBaseURL,
		model:   geminiEmbedModel,
		dim:     geminiEmbedDim,
		hc:      &http.Client{Timeout: 60 * time.Second},
		qcache:  map[string][]float32{},
	}
}

func (g *geminiEmbedder) version() string {
	return fmt.Sprintf("gemini:%s:%d", g.model, g.dim)
}

func (g *geminiEmbedder) close() error {
	g.hc.CloseIdleConnections()
	return nil
}

func (g *geminiEmbedder) embedBatch(texts []string) ([][]float32, error) {
	if len(texts) == 0 {
		return nil, nil
	}
	isQuery := len(texts) == 1
	if isQuery {
		g.mu.Lock()
		v, ok := g.qcache[texts[0]]
		g.mu.Unlock()
		if ok {
			return [][]float32{v}, nil
		}
	}

	taskType := "RETRIEVAL_DOCUMENT"
	timeout := 60 * time.Second
	if isQuery {
		taskType = "RETRIEVAL_QUERY"
		timeout = 3 * time.Second
	}

	out := make([][]float32, 0, len(texts))
	for start := 0; start < len(texts); start += geminiMaxBatchSize {
		chunk := texts[start:min(len(texts), start+geminiMaxBatchSize)]
		vecs, err := g.embedChunk(chunk, taskType, timeout)
		if err != nil {
			return nil, err
		}
		out = append(out, vecs...)
	}

	if isQuery && len(out) == 1 {
		g.mu.Lock()
		g.qcache[texts[0]] = out[0]
		g.mu.Unlock()
	}
	return out, nil
}

func (g *geminiEmbedder) embedChunk(texts []string, taskType string, timeout time.Duration) ([][]float32, error) {
	type part struct {
		Text string `json:"text"`
	}
	type content struct {
		Parts []part `json:"parts"`
	}
	type reqItem struct {
		Model                string  `json:"model"`
		Content              content `json:"content"`
		TaskType             string  `json:"taskType"`
		OutputDimensionality int     `json:"outputDimensionality"`
	}
	reqs := make([]reqItem, len(texts))
	modelPath := "models/" + g.model
	for i, t := range texts {
		if strings.TrimSpace(t) == "" {
			t = " "
		}
		reqs[i] = reqItem{
			Model:                modelPath,
			Content:              content{Parts: []part{{Text: t}}},
			TaskType:             taskType,
			OutputDimensionality: g.dim,
		}
	}
	payload, err := json.Marshal(map[string]any{"requests": reqs})
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	url := fmt.Sprintf("%s/models/%s:batchEmbedContents", strings.TrimRight(g.baseURL, "/"), g.model)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-goog-api-key", g.apiKey)

	resp, err := g.hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("gemini embed %s: %s", resp.Status, strings.TrimSpace(string(b)))
	}

	var res struct {
		Embeddings []struct {
			Values []float32 `json:"values"`
		} `json:"embeddings"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&res); err != nil {
		return nil, err
	}
	if len(res.Embeddings) != len(texts) {
		return nil, fmt.Errorf("gemini embed: %d vectors for %d texts", len(res.Embeddings), len(texts))
	}

	vecs := make([][]float32, len(res.Embeddings))
	for i, e := range res.Embeddings {
		vecs[i] = normalizeVec(e.Values)
	}
	return vecs, nil
}

func normalizeVec(v []float32) []float32 {
	var sum float64
	for _, x := range v {
		sum += float64(x) * float64(x)
	}
	if sum == 0 {
		return v
	}
	inv := float32(1.0 / math.Sqrt(sum))
	out := make([]float32, len(v))
	for i, x := range v {
		out[i] = x * inv
	}
	return out
}
