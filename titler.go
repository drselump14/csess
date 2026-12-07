package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"go.yaml.in/yaml/v3"
)

// Topic titles from a local model: the first prompt of a topic is often a
// poor title ("ok go with 2"), so a model on the user's own machine (by
// default mailsync's summary endpoints: Ollama on the Bazzite PC, then its
// CPU-only instance, then Osaurus on this Mac) names each topic of a
// multi-topic session. It sees only the user's prompts of that topic.
// Titles are cached; with no endpoint answering, first-prompt titles stay.

// llmEndpoint is one OpenAI-compatible /v1 API and the model to use there.
type llmEndpoint struct {
	Endpoint  string `yaml:"endpoint"`
	Model     string `yaml:"model"`
	Reasoning string `yaml:"reasoning"` // sent as reasoning_effort ("none" for qwen3)
	Parallel  int    `yaml:"parallel"`
}

func defaultLLMConfig() string {
	if p := os.Getenv("CSESS_LLM_CONFIG"); p != "" {
		return p
	}
	return filepath.Join(home, ".config", "mailsync", "config.yaml")
}

// loadLLMEndpoints reads the summary: block of a mailsync config (endpoint,
// model, reasoning, parallel, fallback, fallbacks). Missing file or block:
// none (titles stay first prompts).
func loadLLMEndpoints(path string) []llmEndpoint {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var cfg struct {
		Summary struct {
			llmEndpoint `yaml:",inline"`
			Fallback    llmEndpoint   `yaml:"fallback"`
			Fallbacks   []llmEndpoint `yaml:"fallbacks"`
		} `yaml:"summary"`
	}
	if yaml.Unmarshal(b, &cfg) != nil {
		return nil
	}
	var out []llmEndpoint
	for _, e := range append([]llmEndpoint{cfg.Summary.llmEndpoint, cfg.Summary.Fallback}, cfg.Summary.Fallbacks...) {
		if e.Endpoint != "" {
			out = append(out, e)
		}
	}
	return out
}

// llmHTTP gives up connecting after a few seconds: a machine that is off or
// asleep on a tailnet doesn't refuse, it doesn't answer.
var llmHTTP = func() *http.Client {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.DialContext = (&net.Dialer{Timeout: 3 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	return &http.Client{Timeout: 90 * time.Second, Transport: t}
}()

// Titler names topics through the first endpoint that answers.
type Titler struct {
	ends      []llmEndpoint
	cachePath string

	mu        sync.Mutex
	cache     map[string]string // topicKey → title
	dirty     int
	downUntil []time.Time
	chat      func(ctx context.Context, e llmEndpoint, system, user string) (string, error) // tests replace it
}

func defaultTitleCachePath() string {
	return filepath.Join(filepath.Dir(defaultIndexPath()), "topic-titles.json")
}

func newTitler(ends []llmEndpoint, cachePath string) *Titler {
	t := &Titler{ends: ends, cachePath: cachePath, cache: map[string]string{}, downUntil: make([]time.Time, len(ends)), chat: chatOnce}
	if b, err := os.ReadFile(cachePath); err == nil {
		json.Unmarshal(b, &t.cache)
	}
	return t
}

// topicKey changes when the topic's prompts do (its last topic grows while
// a session goes on), so a title is redone only then.
func topicKey(s *Session, t Topic) string {
	h := sha256.New()
	fmt.Fprintf(h, "v1\x00%s\x00%d\x00", s.ID, t.Start)
	for _, p := range s.Prompts[t.Start:t.End] {
		h.Write([]byte(p))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil)[:12])
}

// Cached is the title for key, if one was made.
func (t *Titler) Cached(key string) (string, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	v, ok := t.cache[key]
	return v, ok
}

const titleSystem = `You name one topic of a chat between a developer and a coding assistant.
Input: the project directory, then the developer's messages in that topic, in order.
Reply with ONLY the title: 3 to 8 words, in English, specific (name the tool, project, feature or problem), no quotes, no final period.
Good: "Pin and rename sessions in csess", "Bazzite Ollama runs while gaming", "Humidifier placement in the office".
Bad: "Discussion about changes", "User asks questions", "gc confirmation".`

// titleInput is what the model sees: the dir and the topic's real prompts.
func titleInput(s *Session, tp Topic) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Project dir: %s\nMessages:\n", shortPath(s.CWD))
	for i := tp.Start; i < tp.End && b.Len() < 2500; i++ {
		if p := s.Prompts[i]; substantive(p) {
			fmt.Fprintf(&b, "- %s\n", clip(reNoise.ReplaceAllString(oneLine(p), ""), 220))
		}
	}
	return b.String()
}

var reThink = regexp.MustCompile(`(?s)<think>.*?</think>`)

// cleanTitle keeps the first line of a reply, without quotes, a "Title:"
// label or a final period.
func cleanTitle(out string) string {
	out = strings.TrimSpace(reThink.ReplaceAllString(out, ""))
	if i := strings.IndexByte(out, '\n'); i >= 0 {
		out = out[:i]
	}
	const junk = "\"'`*“”「」. "
	out = strings.Trim(out, junk)
	for _, l := range []string{"Title:", "title:", "TITLE:"} {
		out = strings.TrimPrefix(out, l)
	}
	out = strings.Trim(out, junk)
	return clip(out, 90)
}

// Title names topic tp of s, from the cache or the first endpoint up.
func (t *Titler) Title(ctx context.Context, s *Session, tp Topic) (string, error) {
	key := topicKey(s, tp)
	if v, ok := t.Cached(key); ok {
		return v, nil
	}
	in := titleInput(s, tp)
	var lastErr error
	for i, e := range t.ends {
		t.mu.Lock()
		down := time.Now().Before(t.downUntil[i])
		t.mu.Unlock()
		if down {
			continue
		}
		out, err := t.chat(ctx, e, titleSystem, in)
		if err != nil {
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			lastErr = err
			t.mu.Lock()
			t.downUntil[i] = time.Now().Add(time.Minute)
			t.mu.Unlock()
			continue
		}
		title := cleanTitle(out)
		if title == "" {
			return "", fmt.Errorf("empty title from %s", e.Endpoint)
		}
		t.mu.Lock()
		t.cache[key] = title
		t.dirty++
		t.mu.Unlock()
		return title, nil
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("no title endpoint answering")
	}
	return "", lastErr
}

// Save writes the cache if titles were added.
func (t *Titler) Save() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.dirty == 0 || t.cachePath == "" {
		return nil
	}
	b, err := json.Marshal(t.cache)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(t.cachePath), 0o755); err != nil {
		return err
	}
	tmp := t.cachePath + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	t.dirty = 0
	return os.Rename(tmp, t.cachePath)
}

// chatOnce asks e for one short reply.
func chatOnce(ctx context.Context, e llmEndpoint, system, user string) (string, error) {
	body := map[string]any{
		"model":       e.Model,
		"temperature": 0,
		"max_tokens":  40,
		"messages":    []map[string]string{{"role": "system", "content": system}, {"role": "user", "content": user}},
	}
	if e.Reasoning != "" {
		body["reasoning_effort"] = e.Reasoning
	}
	data, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(e.Endpoint, "/")+"/chat/completions", bytes.NewReader(data))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := llmHTTP.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return "", fmt.Errorf("%s: HTTP %d: %s", e.Endpoint, resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	var out struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", err
	}
	if len(out.Choices) == 0 {
		return "", fmt.Errorf("%s: no choices", e.Endpoint)
	}
	return out.Choices[0].Message.Content, nil
}

// titleMsg is one topic named (or the run over: done).
type titleMsg struct {
	sess  *Session
	key   string
	title string
	done  bool
	err   error
}

type titleJob struct {
	s    *Session // a snapshot copy: read off the UI goroutine
	orig *Session
	tp   Topic
	key  string
}

// runTitles names jobs with up to par requests at once, sending each title
// on ch, then a done message.
func (t *Titler) runTitles(jobs []titleJob, par int, ch chan<- titleMsg) {
	var wg sync.WaitGroup
	next := make(chan titleJob)
	var firstErr error
	var errOnce sync.Once
	for range max(1, par) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range next {
				title, err := t.Title(context.Background(), j.s, j.tp)
				if err != nil {
					errOnce.Do(func() { firstErr = err })
					continue
				}
				ch <- titleMsg{sess: j.orig, key: j.key, title: title}
			}
		}()
	}
	for _, j := range jobs {
		next <- j
	}
	close(next)
	wg.Wait()
	t.Save()
	ch <- titleMsg{done: true, err: firstErr}
}

func waitTitle(ch <-chan titleMsg) tea.Cmd {
	return func() tea.Msg { return <-ch }
}
