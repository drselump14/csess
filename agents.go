package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// agentSpec is one entry in the shared ~/.config/agents.json registry that
// csess, ags and tabswitcher all read. Adding an agent of an existing Kind is
// a config edit; only a brand new Kind needs a parser (see Scan).
type agentSpec struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Kind      string   `json:"kind"` // claude | agy | opencode
	Tag       string   `json:"tag"`
	Color     string   `json:"color"`
	Icon      string   `json:"icon"`
	Process   []string `json:"process"`
	ConfigDir string   `json:"config_dir"`
	Profile   string   `json:"profile"`
	Resume    []string `json:"resume"`
	Prompt    []string `json:"prompt"`
	Org       string   `json:"org"`
	Default   bool     `json:"default"`
}

type agentsFile struct {
	Agents []agentSpec `json:"agents"`
}

// builtinAgents mirrors the shipped ~/.config/agents.json so csess still works
// when the file is missing.
func builtinAgents() []agentSpec {
	return []agentSpec{
		{ID: "cwk", Name: "Claude (work)", Kind: "claude", Tag: "cwk", Color: "#D97757",
			Process: []string{"claude"}, ConfigDir: "~/.claude-work", Profile: "work",
			Resume: []string{"claude", "--resume", "{id}"}, Prompt: []string{"claude", "{prompt}"}, Default: true},
		{ID: "cpr", Name: "Claude (personal)", Kind: "claude", Tag: "cpr", Color: "#0D9488",
			Process: []string{"claude"}, ConfigDir: "~/.claude-personal", Profile: "personal",
			Resume: []string{"claude", "--resume", "{id}"}, Prompt: []string{"claude", "{prompt}"}, Default: true},
		{ID: "agy", Name: "Antigravity", Kind: "agy", Tag: "agy", Color: "#6366F1",
			Process: []string{"antigravity", "agy"}, ConfigDir: "~/.gemini/antigravity-cli",
			Profile: "agy", Resume: []string{"agy", "-r", "{id}"},
			Prompt: []string{"agy", "-i", "{prompt}"}, Org: "Antigravity", Default: true},
		{ID: "opencode", Name: "opencode", Kind: "opencode", Tag: "oc", Color: "#52525B",
			Process: []string{"opencode"}, ConfigDir: "~/.local/share/opencode", Profile: "opencode",
			Resume: []string{"opencode", "--session", "{id}"}, Prompt: []string{"opencode", "--prompt", "{prompt}"},
			Org: "OpenCode", Default: true},
	}
}

func agentsConfigPath() string {
	if p := os.Getenv("AGENTS_CONFIG"); p != "" {
		return p
	}
	return filepath.Join(home, ".config", "agents.json")
}

// toolAgentsPath is the per-tool override, applied on top of the global file.
func toolAgentsPath(tool string) string {
	if p := os.Getenv("AGENTS_LOCAL_CONFIG"); p != "" {
		return p
	}
	return filepath.Join(home, ".config", tool, "agents.json")
}

// stripJSONComments removes whole-line // comments so the registry can be
// hand-annotated while staying plain JSON for every language.
func stripJSONComments(b []byte) []byte {
	var out strings.Builder
	for _, line := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "//") {
			continue
		}
		out.WriteString(line)
		out.WriteByte('\n')
	}
	return []byte(out.String())
}

func expandHome(p string) string {
	if p == "~" {
		return home
	}
	if strings.HasPrefix(p, "~/") {
		return filepath.Join(home, p[2:])
	}
	return p
}

func loadAgents() []agentSpec {
	// Layered: built-in defaults < global ~/.config/agents.json <
	// ~/.config/csess/agents.json. Entries merge by id, field by field.
	// Any layer can drop agents from the layers below with a top-level
	// "exclude": ["id", ...] or an entry with "enabled": false.
	var order []string
	merged := map[string]map[string]any{}
	remove := func(id string) {
		if _, ok := merged[id]; !ok {
			return
		}
		delete(merged, id)
		for i, x := range order {
			if x == id {
				order = append(order[:i], order[i+1:]...)
				break
			}
		}
	}
	apply := func(l agentLayer) {
		for _, id := range l.Exclude {
			remove(id)
		}
		for _, e := range l.Agents {
			id, _ := e["id"].(string)
			if id == "" {
				continue
			}
			if en, ok := e["enabled"].(bool); ok && !en {
				remove(id)
				continue
			}
			m, ok := merged[id]
			if !ok {
				m = map[string]any{}
				merged[id] = m
				order = append(order, id)
			}
			for k, v := range e {
				m[k] = v
			}
		}
	}
	for _, a := range builtinAgents() {
		b, _ := json.Marshal(a)
		var m map[string]any
		json.Unmarshal(b, &m)
		apply(agentLayer{Agents: []map[string]any{m}})
	}
	apply(readAgentLayer(agentsConfigPath()))
	apply(readAgentLayer(toolAgentsPath("csess")))

	out := make([]agentSpec, 0, len(order))
	for _, id := range order {
		b, _ := json.Marshal(merged[id])
		var a agentSpec
		if json.Unmarshal(b, &a) != nil {
			continue
		}
		if a.Tag == "" {
			a.Tag = a.ID
		}
		if a.Profile == "" {
			a.Profile = a.ID
		}
		if len(a.Process) == 0 {
			a.Process = []string{a.ID}
		}
		a.ConfigDir = expandHome(a.ConfigDir)
		out = append(out, a)
	}
	if len(out) == 0 {
		return builtinAgents()
	}
	return out
}

// agentLayer is one hand-editable layer: agents to add/override and ids to drop.
type agentLayer struct {
	Exclude []string         `json:"exclude"`
	Agents  []map[string]any `json:"agents"`
}

// readAgentLayer parses one agents.json file (zero value if absent or broken),
// so a bad local file falls back to the layers below it.
func readAgentLayer(path string) agentLayer {
	b, err := os.ReadFile(path)
	if err != nil {
		return agentLayer{}
	}
	var l agentLayer
	if json.Unmarshal(stripJSONComments(b), &l) != nil {
		return agentLayer{}
	}
	return l
}

var agents = loadAgents()

// agentByID returns the spec whose id (or tag) is id.
func agentByID(id string) (agentSpec, bool) {
	for _, a := range agents {
		if a.ID == id || a.Tag == id {
			return a, true
		}
	}
	return agentSpec{}, false
}

// agentForProfile returns the spec that owns a csess/ags profile name.
func agentForProfile(profile string) (agentSpec, bool) {
	for _, a := range agents {
		if a.Profile == profile {
			return a, true
		}
	}
	return agentSpec{}, false
}

func profileKind(profile string) string {
	if a, ok := agentForProfile(profile); ok {
		return a.Kind
	}
	return "claude"
}

// resolveBin finds a command on PATH or in the usual nix/local bin dirs.
func resolveBin(name string) string {
	if p, err := exec.LookPath(name); err == nil {
		return p
	}
	for _, d := range []string{filepath.Join(home, ".nix-profile", "bin"), filepath.Join(home, ".local", "bin")} {
		if p := filepath.Join(d, name); fileExists(p) {
			return p
		}
	}
	return name
}

// agentEnv is the environment for running an agent. Claude gets its own
// CLAUDE_CONFIG_DIR; other agents run with it unset.
func agentEnv(spec agentSpec) []string {
	if spec.Kind != "claude" {
		return envWithout("CLAUDE_CONFIG_DIR")
	}
	var env []string
	for _, e := range os.Environ() {
		if !strings.HasPrefix(e, "CLAUDE_CONFIG_DIR=") {
			env = append(env, e)
		}
	}
	if filepath.Clean(spec.ConfigDir) != filepath.Clean(knownProfiles["default"]) {
		env = append(env, "CLAUDE_CONFIG_DIR="+spec.ConfigDir)
	}
	return env
}

// fillTemplate expands a resume/prompt argv template, replacing {id}/{prompt}.
func fillTemplate(tmpl []string, id, prompt string) []string {
	out := make([]string, len(tmpl))
	for i, a := range tmpl {
		a = strings.ReplaceAll(a, "{id}", id)
		a = strings.ReplaceAll(a, "{prompt}", prompt)
		out[i] = a
	}
	return out
}

// buildKnownProfiles maps profile name -> data dir from the registry, plus the
// default ~/.claude profile.
func buildKnownProfiles() map[string]string {
	m := map[string]string{"default": filepath.Join(home, ".claude")}
	for _, a := range agents {
		m[a.Profile] = a.ConfigDir
	}
	return m
}

// defaultProfilesSpec is the -profiles default: every agent marked default.
func defaultProfilesSpec() string {
	var names []string
	for _, a := range agents {
		if a.Default {
			names = append(names, a.Profile)
		}
	}
	if len(names) == 0 {
		return "work,personal,agy,opencode"
	}
	return strings.Join(names, ",")
}
