package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Client for embedd (github.com/drselump14/embedd), the local embedding
// service: HTTP over a unix socket, POST /v1/embed {"texts":[...]} →
// {"version","dim","vectors"}, GET /v1/version.

func defaultEmbeddSock() string {
	if s := os.Getenv("EMBEDD_SOCK"); s != "" {
		return s
	}
	return filepath.Join(home, ".local", "state", "embedd", "embedd.sock")
}

type embeddClient struct {
	hc  *http.Client
	ver string
}

// dialEmbedd connects and reads the service version; fails fast when the
// service isn't running.
func dialEmbedd(sock string) (*embeddClient, error) {
	c := &embeddClient{hc: &http.Client{
		Timeout: 30 * time.Second,
		Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			d := net.Dialer{Timeout: 200 * time.Millisecond}
			return d.DialContext(ctx, "unix", sock)
		}},
	}}
	var v struct {
		Version string `json:"version"`
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := c.do(ctx, "GET", "/v1/version", nil, &v); err != nil {
		return nil, err
	}
	if v.Version == "" {
		return nil, fmt.Errorf("embedd: empty version")
	}
	c.ver = v.Version
	return c, nil
}

func (c *embeddClient) do(ctx context.Context, method, path string, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://embedd"+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("X-Embedd-Client", "csess") // shown by `embedd status`
	resp, err := c.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("embedd %s: %s", resp.Status, strings.TrimSpace(string(b)))
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func (c *embeddClient) version() string { return c.ver }
func (c *embeddClient) close() error    { c.hc.CloseIdleConnections(); return nil }

func (c *embeddClient) embedBatch(texts []string) ([][]float32, error) {
	timeout := 30 * time.Second
	if len(texts) == 1 {
		timeout = 500 * time.Millisecond // per keystroke: skip meaning rather than lag
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	var r struct {
		Version string      `json:"version"`
		Vectors [][]float32 `json:"vectors"`
	}
	if err := c.do(ctx, "POST", "/v1/embed", map[string]any{"texts": texts}, &r); err != nil {
		return nil, err
	}
	if len(r.Vectors) != len(texts) {
		return nil, fmt.Errorf("embedd: %d vectors for %d texts", len(r.Vectors), len(texts))
	}
	return r.Vectors, nil
}
