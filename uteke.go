package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// UtekeConfig holds connection details for the Uteke HTTP API.
type UtekeConfig struct {
	BaseURL string
	Auth    string
}

type utekeItem struct {
	ID        string   `json:"id"`
	Content   string   `json:"content"`
	Tags      []string `json:"tags"`
	CreatedAt string   `json:"created_at"`
}

func defaultUtekeConfig() UtekeConfig {
	if v, ok := os.LookupEnv("CSESS_UTEKE_URL"); ok {
		if v == "" {
			return UtekeConfig{}
		}
		return UtekeConfig{
			BaseURL: normalizeUtekeURL(v),
			Auth:    os.Getenv("CSESS_UTEKE_TOKEN"),
		}
	}
	cfgPath := filepath.Join(home, ".gemini", "config", "mcp_config.json")
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		return UtekeConfig{}
	}
	var cfg struct {
		MCPServers map[string]struct {
			URL     string            `json:"url"`
			Headers map[string]string `json:"headers"`
		} `json:"mcpServers"`
	}
	if json.Unmarshal(raw, &cfg) != nil {
		return UtekeConfig{}
	}
	u, ok := cfg.MCPServers["uteke"]
	if !ok || u.URL == "" {
		return UtekeConfig{}
	}
	return UtekeConfig{
		BaseURL: normalizeUtekeURL(u.URL),
		Auth:    u.Headers["Authorization"],
	}
}

func normalizeUtekeURL(u string) string {
	u = strings.TrimSpace(u)
	u = strings.TrimSuffix(u, "/mcp")
	return strings.TrimRight(u, "/")
}

// ReadUteke fetches Uteke memories for ss's projects and matches them to
// sessions by session:<id> tag or project + timestamp window.
func ReadUteke(cfg UtekeConfig, ss []*Session) (map[string]*Mem, error) {
	if cfg.BaseURL == "" || len(ss) == 0 {
		return nil, nil
	}

	byProj := map[string][]*Session{}
	byID := map[string]*Session{}
	var projs []string
	for _, s := range ss {
		if s.ID != "" {
			byID[s.ID] = s
		}
		if s.CWD == "" {
			continue
		}
		p := filepath.Base(filepath.Clean(s.CWD))
		if p == "" || p == "." || p == string(filepath.Separator) {
			continue
		}
		if _, seen := byProj[p]; !seen {
			projs = append(projs, p)
		}
		byProj[p] = append(byProj[p], s)
	}
	if len(projs) == 0 {
		return nil, nil
	}

	client := &http.Client{Timeout: 4 * time.Second}
	type projRes struct {
		proj  string
		items []utekeItem
		err   error
	}
	jobs := make(chan string, len(projs))
	for _, p := range projs {
		jobs <- p
	}
	close(jobs)

	results := make([]projRes, 0, len(projs))
	var mu sync.Mutex
	var wg sync.WaitGroup
	workers := min(6, len(projs))
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for p := range jobs {
				items, err := fetchUtekeList(client, cfg, "project:"+p, 200)
				mu.Lock()
				results = append(results, projRes{proj: p, items: items, err: err})
				mu.Unlock()
			}
		}()
	}
	wg.Wait()

	var firstErr error
	okCount := 0
	type timedSummary struct {
		ts time.Time
		s  MemSummary
	}
	type timedObs struct {
		ts time.Time
		o  MemObs
	}
	sums := map[string][]timedSummary{}
	obs := map[string][]timedObs{}

	for _, r := range results {
		if r.err != nil {
			if firstErr == nil {
				firstErr = r.err
			}
			continue
		}
		okCount++
		candidates := byProj[r.proj]
		for _, it := range r.items {
			ts, _ := parseUtekeTime(it.CreatedAt)
			target := matchUtekeSession(it, ts, candidates, byID)
			if target == nil {
				continue
			}
			if slices.Contains(it.Tags, "session-summary") {
				if sum, ok := parseUtekeSummary(it.Content); ok {
					sums[target.ID] = append(sums[target.ID], timedSummary{ts: ts, s: sum})
				}
			} else if slices.Contains(it.Tags, "observation") {
				if o, ok := parseUtekeObs(it.Content, it.Tags); ok {
					obs[target.ID] = append(obs[target.ID], timedObs{ts: ts, o: o})
				}
			} else if slices.Contains(it.Tags, "session-handoff") {
				if o, ok := parseUtekeHandoff(it.Content); ok {
					obs[target.ID] = append(obs[target.ID], timedObs{ts: ts, o: o})
				}
			}
		}
	}
	if okCount == 0 && firstErr != nil {
		return nil, firstErr
	}

	out := map[string]*Mem{}
	for _, s := range ss {
		ssList := sums[s.ID]
		ooList := obs[s.ID]
		if len(ssList) == 0 && len(ooList) == 0 {
			continue
		}
		sort.SliceStable(ssList, func(i, j int) bool { return ssList[i].ts.Before(ssList[j].ts) })
		sort.SliceStable(ooList, func(i, j int) bool { return ooList[i].ts.Before(ooList[j].ts) })
		m := &Mem{
			Summaries: make([]MemSummary, len(ssList)),
			Obs:       make([]MemObs, len(ooList)),
		}
		for i, x := range ssList {
			m.Summaries[i] = x.s
		}
		for i, x := range ooList {
			m.Obs[i] = x.o
		}
		out[s.ID] = m
	}
	return out, nil
}

func fetchUtekeList(client *http.Client, cfg UtekeConfig, tag string, limit int) ([]utekeItem, error) {
	body, err := json.Marshal(struct {
		Tag   string `json:"tag"`
		Limit int    `json:"limit"`
	}{Tag: tag, Limit: limit})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequest(http.MethodPost, cfg.BaseURL+"/list", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if cfg.Auth != "" {
		req.Header.Set("Authorization", cfg.Auth)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("uteke /list %s: HTTP %d", tag, resp.StatusCode)
	}
	var items []utekeItem
	if err := json.NewDecoder(resp.Body).Decode(&items); err != nil {
		return nil, err
	}
	return items, nil
}

func parseUtekeTime(s string) (time.Time, bool) {
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t, true
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, true
	}
	return time.Time{}, false
}

func matchUtekeSession(it utekeItem, ts time.Time, candidates []*Session, byID map[string]*Session) *Session {
	for _, tag := range it.Tags {
		if sid, ok := strings.CutPrefix(tag, "session:"); ok && sid != "" {
			if s := byID[sid]; s != nil {
				return s
			}
		}
	}
	if ts.IsZero() {
		return nil
	}
	var best *Session
	bestExact := false
	var bestDist time.Duration
	for _, s := range candidates {
		if s.Updated.IsZero() {
			continue
		}
		start := s.Started
		if start.IsZero() {
			start = s.Updated.Add(-2 * time.Hour)
		}
		if ts.Before(start.Add(-2*time.Minute)) || ts.After(s.Updated.Add(10*time.Minute)) {
			continue
		}
		exact := !ts.Before(start) && !ts.After(s.Updated)
		dist := ts.Sub(s.Updated)
		if dist < 0 {
			dist = -dist
		}
		if best == nil || (exact && !bestExact) || (exact == bestExact && dist < bestDist) {
			best, bestExact, bestDist = s, exact, dist
		}
	}
	return best
}

func parseUtekeSummary(content string) (MemSummary, bool) {
	var out MemSummary
	var cur *string
	for _, line := range strings.Split(content, "\n") {
		if strings.HasPrefix(line, "[") && strings.Contains(line, "| session-summary]") {
			continue
		}
		switch {
		case strings.HasPrefix(line, "Request:"):
			cur = &out.Request
			*cur = strings.TrimSpace(strings.TrimPrefix(line, "Request:"))
		case strings.HasPrefix(line, "Investigated:"):
			cur = &out.Investigated
			*cur = strings.TrimSpace(strings.TrimPrefix(line, "Investigated:"))
		case strings.HasPrefix(line, "Learned:"):
			cur = &out.Learned
			*cur = strings.TrimSpace(strings.TrimPrefix(line, "Learned:"))
		case strings.HasPrefix(line, "Completed:"):
			cur = &out.Completed
			*cur = strings.TrimSpace(strings.TrimPrefix(line, "Completed:"))
		case strings.HasPrefix(line, "Next steps:"):
			cur = &out.NextSteps
			*cur = strings.TrimSpace(strings.TrimPrefix(line, "Next steps:"))
		case strings.HasPrefix(line, "Notes:"):
			cur = &out.Notes
			*cur = strings.TrimSpace(strings.TrimPrefix(line, "Notes:"))
		default:
			if cur != nil && strings.TrimSpace(line) != "" {
				if *cur != "" {
					*cur += "\n"
				}
				*cur += strings.TrimSpace(line)
			}
		}
	}
	if out.Request == "" && out.Investigated == "" && out.Learned == "" && out.Completed == "" && out.NextSteps == "" && out.Notes == "" {
		return out, false
	}
	return out, true
}

func parseUtekeObs(content string, tags []string) (MemObs, bool) {
	var out MemObs
	for _, tag := range tags {
		if t, ok := strings.CutPrefix(tag, "type:"); ok && t != "" {
			out.Type = t
			break
		}
	}
	lines := strings.Split(strings.TrimSpace(content), "\n")
	if len(lines) == 0 {
		return out, false
	}
	first := lines[0]
	if strings.HasPrefix(first, "[") {
		if idx := strings.Index(first, "]"); idx != -1 {
			head := first[1:idx]
			if out.Type == "" {
				if _, t, ok := strings.Cut(head, "|"); ok {
					out.Type = strings.TrimSpace(t)
				}
			}
			out.Title = strings.TrimSpace(first[idx+1:])
		}
	}
	if out.Title == "" {
		out.Title = strings.TrimSpace(first)
	}
	if out.Type == "" {
		out.Type = "observation"
	}
	inFacts := false
	for _, line := range lines[1:] {
		t := strings.TrimSpace(line)
		if t == "" {
			continue
		}
		if t == "Facts:" {
			inFacts = true
			continue
		}
		if inFacts {
			if f, ok := strings.CutPrefix(t, "- "); ok {
				out.Facts = append(out.Facts, strings.TrimSpace(f))
			} else {
				out.Facts = append(out.Facts, t)
			}
		} else if out.Subtitle == "" {
			out.Subtitle = t
		}
	}
	return out, out.Title != ""
}

func parseUtekeHandoff(content string) (MemObs, bool) {
	lines := strings.Split(strings.TrimSpace(content), "\n")
	var body []string
	for i, line := range lines {
		if i == 0 && strings.HasPrefix(line, "[") && strings.Contains(line, "session-handoff]") {
			continue
		}
		if t := strings.TrimSpace(line); t != "" {
			body = append(body, t)
		}
	}
	if len(body) == 0 {
		return MemObs{}, false
	}
	return MemObs{
		Type:  "handoff",
		Title: body[0],
		Facts: body[1:],
	}, true
}
