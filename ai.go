package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

const (
	aiMaxChars     = 120_000          // total index size sent per query (~35k tokens)
	aiPromptBudget = 360              // runes of prompt text per unsummarized session
	aiTimeout      = 90 * time.Second // whole aichat call
)

// aiResultMsg carries a finished AI search back into the TUI.
type aiResultMsg struct {
	seq  int
	hits []*Session
	err  error
}

// runAichat runs aichat with input on stdin and returns its stdout.
// Replaced in tests.
var runAichat = func(ctx context.Context, model, input string) (string, error) {
	args := []string{"-S"}
	if model != "" {
		args = append(args, "-m", model)
	}
	args = append(args, "Follow the instructions above.")
	cmd := exec.CommandContext(ctx, "aichat", args...)
	cmd.Stdin = strings.NewReader(input)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return "", fmt.Errorf("aichat timed out after %s", aiTimeout)
		}
		if msg := strings.TrimSpace(errb.String()); msg != "" {
			return "", fmt.Errorf("aichat: %s", firstLine(msg, 120))
		}
		return "", fmt.Errorf("aichat: %w", err)
	}
	return out.String(), nil
}

// aiSearchCmd asks aichat which candidates answer query, best first.
func aiSearchCmd(seq int, model, query string, candidates []*Session) tea.Cmd {
	input, n := buildAIPrompt(query, candidates)
	candidates = candidates[:n]
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), aiTimeout)
		defer cancel()
		out, err := runAichat(ctx, model, input)
		if err != nil {
			return aiResultMsg{seq: seq, err: err}
		}
		idx, err := parseAIRanking(out, len(candidates))
		if err != nil {
			return aiResultMsg{seq: seq, err: err}
		}
		hits := make([]*Session, len(idx))
		for i, n := range idx {
			hits[i] = candidates[n]
		}
		return aiResultMsg{seq: seq, hits: hits}
	}
}

// buildAIPrompt renders the instructions plus a compact numbered index of
// the newest sessions that fit aiMaxChars; it returns how many were included.
// Summarized sessions (csess -index) use their summary and keywords instead of raw prompts.
func buildAIPrompt(query string, ss []*Session) (string, int) {
	var b strings.Builder
	b.WriteString(`You are a search engine over a user's past Claude Code coding sessions.
Below is a numbered index. Each entry has a title, profile, working dir, git branch,
last-active date, and the user's prompts from that session (truncated).

Find the sessions that best match the QUERY. The query may be vague, describe a
task, a bug, a tool, a time ("last week"), or a project. Match on meaning, not just keywords.

Reply with ONLY a JSON array of entry numbers, most relevant first, at most 15,
e.g. [12, 3, 40]. Reply [] if nothing is relevant. No prose, no code fences.

`)
	fmt.Fprintf(&b, "Today: %s\n\nINDEX:\n", time.Now().Format("2006-01-02 Mon"))
	n := 0
	for i, s := range ss {
		e := indexLine(i, s)
		if n > 0 && b.Len()+len(e) > aiMaxChars {
			break
		}
		b.WriteString(e)
		n++
	}
	fmt.Fprintf(&b, "\nQUERY: %s\n", query)
	return b.String(), n
}

func indexLine(i int, s *Session) string {
	var b strings.Builder
	fmt.Fprintf(&b, "[%d] %s | %s | %s", i, oneLine(s.Title), s.Profile, shortPath(s.CWD))
	if s.Branch != "" {
		fmt.Fprintf(&b, " | %s", s.Branch)
	}
	fmt.Fprintf(&b, " | %s\n", s.Updated.Local().Format("2006-01-02"))
	if s.Summary != "" {
		fmt.Fprintf(&b, "  %s\n", s.Summary)
		if s.Keywords != "" {
			fmt.Fprintf(&b, "  keywords: %s\n", s.Keywords)
		}
		if len(s.Prompts) > s.SummaryPrompts { // newer prompts since summary
			fmt.Fprintf(&b, "  - %s\n", clip(oneLine(s.Prompts[len(s.Prompts)-1]), 160))
		}
		return b.String()
	}
	budget := aiPromptBudget
	for _, p := range s.Prompts {
		if budget <= 0 {
			break
		}
		p = clip(oneLine(p), min(budget, 160))
		budget -= len([]rune(p))
		fmt.Fprintf(&b, "  - %s\n", p)
	}
	return b.String()
}

var reInts = regexp.MustCompile(`\d+`)

// parseAIRanking extracts valid, de-duplicated indices < n from model output.
func parseAIRanking(out string, n int) ([]int, error) {
	out = strings.TrimSpace(out)
	var raw []int
	if i, j := strings.Index(out, "["), strings.LastIndex(out, "]"); i >= 0 && j > i {
		if json.Unmarshal([]byte(out[i:j+1]), &raw) != nil {
			raw = nil
			for _, m := range reInts.FindAllString(out[i:j+1], -1) {
				var v int
				fmt.Sscan(m, &v)
				raw = append(raw, v)
			}
		}
	} else if out == "" {
		return nil, errors.New("aichat returned nothing")
	} else {
		return nil, fmt.Errorf("unexpected aichat reply: %s", firstLine(out, 80))
	}
	seen := map[int]bool{}
	var idx []int
	for _, v := range raw {
		if v >= 0 && v < n && !seen[v] {
			seen[v] = true
			idx = append(idx, v)
		}
	}
	return idx, nil
}
