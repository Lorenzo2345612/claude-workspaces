package main

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// Codex keeps each conversation in $CODEX_HOME/sessions/YYYY/MM/DD/rollout-<time>-<id>.jsonl and
// the names it gives them in $CODEX_HOME/session_index.jsonl.

// codexHome is the Codex home directory this alias uses.
func (a ClaudeAlias) codexHome() string {
	for _, kv := range a.Env {
		if k, v, ok := strings.Cut(kv, "="); ok && k == "CODEX_HOME" && v != "" {
			return expandHome(v)
		}
	}
	if v := os.Getenv("CODEX_HOME"); v != "" {
		return expandHome(v)
	}
	return filepath.Join(homeDir(), ".codex")
}

// codexHomes lists the distinct Codex homes of the configured aliases, resolved through symlinks.
func codexHomes(cfg Config) []string {
	var out []string
	seen := map[string]bool{}
	for _, a := range cfg.claudeAliases() {
		if !a.isCodex() {
			continue
		}
		real, err := filepath.EvalSymlinks(a.codexHome())
		if err != nil || seen[real] {
			continue
		}
		seen[real] = true
		out = append(out, real)
	}
	return out
}

// codexRolloutID extracts the conversation ID (a UUID, 36 characters) from a rollout file name.
func codexRolloutID(path string) string {
	base := strings.TrimSuffix(filepath.Base(path), ".jsonl")
	if !strings.HasPrefix(base, "rollout-") || len(base) < 36 {
		return ""
	}
	return base[len(base)-36:]
}

// codexRollouts lists the rollout files of a Codex home whose ID starts with prefix ("" for all).
func codexRollouts(home, prefix string) []string {
	matches, _ := filepath.Glob(filepath.Join(home, "sessions", "*", "*", "*", "rollout-*"+prefix+"*.jsonl"))
	var out []string
	for _, m := range matches {
		if id := codexRolloutID(m); id != "" && strings.HasPrefix(id, prefix) {
			out = append(out, m)
		}
	}
	return out
}

// codexHomeOf is the Codex home a rollout file belongs to.
func codexHomeOf(path string) string {
	return filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(path)))))
}

// isCodexRollout tells a Codex rollout from a Claude transcript by its path.
func isCodexRollout(path string) bool {
	return strings.HasPrefix(filepath.Base(path), "rollout-") &&
		filepath.Base(filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(path))))) == "sessions"
}

// codexThreadNames reads the names Codex gave its conversations: the last entry of an ID wins.
func codexThreadNames(home string) map[string]string {
	names := map[string]string{}
	f, err := os.Open(filepath.Join(home, "session_index.jsonl"))
	if err != nil {
		return names
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<16), 1<<20)
	for sc.Scan() {
		var e struct {
			ID   string `json:"id"`
			Name string `json:"thread_name"`
		}
		if json.Unmarshal(sc.Bytes(), &e) == nil && e.ID != "" && e.Name != "" {
			names[e.ID] = e.Name
		}
	}
	return names
}

// readCodexSummaryFrom reads the working directory and first typed prompt of a rollout, from
// byte offset off. Only conversations a person had in Codex (the terminal or the editor) count:
// exec runs and subagents are marked skip. Once the prompt is known nothing more is read.
func readCodexSummaryFrom(path string, off int64, first, cwd string) (string, string, int64, bool) {
	if first != "" {
		return first, cwd, off, false
	}
	transcriptSummaryReads.Add(1)
	fh, err := os.Open(path)
	if err != nil {
		return first, cwd, off, false
	}
	defer fh.Close()
	if _, err := fh.Seek(off, io.SeekStart); err != nil {
		return first, cwd, off, false
	}
	r := bufio.NewReaderSize(fh, 1<<16)
	for first == "" {
		line, err := r.ReadBytes('\n')
		if err != nil {
			break // EOF: a trailing line without newline is incomplete
		}
		off += int64(len(line))
		switch {
		case bytesContains(line, `"type":"session_meta"`):
			var e struct {
				Payload struct {
					Cwd          string          `json:"cwd"`
					Source       json.RawMessage `json:"source"`
					ThreadSource string          `json:"thread_source"`
				} `json:"payload"`
			}
			if json.Unmarshal(line, &e) != nil {
				continue
			}
			var source string
			_ = json.Unmarshal(e.Payload.Source, &source)
			if (source != "cli" && source != "vscode") || (e.Payload.ThreadSource != "" && e.Payload.ThreadSource != "user") {
				return "", e.Payload.Cwd, off, true
			}
			cwd = e.Payload.Cwd
		case bytesContains(line, `"role":"user"`):
			first = codexPrompt(line)
		}
	}
	return first, cwd, off, false
}

// codexPrompt extracts the text a person typed from a rollout's user message, ignoring the
// instructions and context Codex sends as user messages of its own.
func codexPrompt(line []byte) string {
	var e struct {
		Type    string `json:"type"`
		Payload struct {
			Type    string `json:"type"`
			Role    string `json:"role"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"payload"`
	}
	if json.Unmarshal(line, &e) != nil || e.Type != "response_item" || e.Payload.Type != "message" || e.Payload.Role != "user" {
		return ""
	}
	for _, c := range e.Payload.Content {
		if c.Type != "input_text" {
			continue
		}
		text := strings.Join(strings.Fields(c.Text), " ")
		if text == "" || strings.HasPrefix(text, "<") || strings.HasPrefix(text, "# AGENTS.md") {
			continue
		}
		return text
	}
	return ""
}

// findCodexConversations looks a Codex conversation up by (the first characters of) its ID.
func findCodexConversations(q string, cfg Config, seenID map[string]bool) []foundConv {
	var out []foundConv
	var g *aliasGuesser
	for _, home := range codexHomes(cfg) {
		var names map[string]string
		for _, m := range codexRollouts(home, q) {
			id := codexRolloutID(m)
			if seenID[id] {
				continue
			}
			seenID[id] = true
			if names == nil {
				names = codexThreadNames(home)
			}
			first, cwd, _, skip := readCodexSummaryFrom(m, 0, "", "")
			if skip {
				continue
			}
			c := recentConv{ID: id, Title: names[id], First: first, Codex: true}
			if g == nil {
				g = newAliasGuesser(cfg)
			}
			c.Alias = g.guessCodex(id, m)
			if st, err := os.Stat(m); err == nil {
				c.Modified = st.ModTime()
			}
			out = append(out, foundConv{conv: c, cwd: cwd, path: m})
		}
	}
	return out
}

// guessCodex proposes the Codex alias to reopen a Codex conversation with: the one cw last ran
// it with, else the default alias when it is a Codex one and reaches the conversation's home,
// else the first Codex alias that does, else the first Codex alias.
func (g *aliasGuesser) guessCodex(id, path string) string {
	if a, ok := g.known[id]; ok {
		return a
	}
	a := g.computeCodex(id, path)
	g.known[id] = a
	return a
}

func (g *aliasGuesser) computeCodex(id, path string) string {
	cfg := g.cfg
	if last := g.last[id]; last != "" && cfg.claudeAlias(last).isCodex() {
		return cfg.claudeAlias(last).Name
	}
	home, _ := filepath.EvalSymlinks(codexHomeOf(path))
	var reach []ClaudeAlias
	fallback := ""
	for _, a := range cfg.claudeAliases() {
		if !a.isCodex() {
			continue
		}
		if fallback == "" {
			fallback = a.Name
		}
		if h, err := filepath.EvalSymlinks(a.codexHome()); err == nil && h == home {
			reach = append(reach, a)
		}
	}
	for _, a := range reach {
		if a.Name == cfg.defaultAlias() {
			return a.Name
		}
	}
	if len(reach) > 0 {
		return reach[0].Name
	}
	return fallback
}

// conversationSlot points s, a new session with the alias the user chose, at conversation c. A
// conversation of the same agent resumes in place (resuming is true); one of the other agent is
// handed over through the configured resume skill.
func conversationSlot(s Slot, c recentConv, cfg Config) (Slot, bool, error) {
	s.SessionID = c.ID
	chosen := cfg.claudeAlias(s.ClaudeAlias)
	if chosen.isCodex() == c.Codex {
		return s, true, nil
	}
	target := "claude"
	if chosen.isCodex() {
		target = "codex"
	}
	source := s
	source.ClaudeAlias = c.Alias
	next, err := handoffSlot(source, target, cfg, chosen.Name)
	return next, false, err
}
