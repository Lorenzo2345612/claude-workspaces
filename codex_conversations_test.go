package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeCodexRollout(t *testing.T, home, id, source, cwd, prompt string) string {
	t.Helper()
	dir := filepath.Join(home, "sessions", "2026", "12", "03")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	raw := `{"type":"session_meta","payload":{"id":"` + id + `","cwd":"` + cwd + `","source":` + source + `,"thread_source":"user"}}` + "\n" +
		`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"# AGENTS.md instructions for ` + cwd + `"}]}}` + "\n" +
		`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"<environment_context>x</environment_context>"}]}}` + "\n" +
		`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"` + prompt + `"}]}}` + "\n"
	path := filepath.Join(dir, "rollout-2026-12-03T11-57-07-"+id+".jsonl")
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCodexConversationsAreResumable(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("SHELL", "")
	t.Setenv("CODEX_HOME", "")
	t.Setenv("CW_DATA_DIR", filepath.Join(home, "cw"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, "claude"))
	cfg := defaultConfig()
	codex := filepath.Join(home, ".codex")
	id := "01a23d0d-8c94-7fb0-ab34-b9fc2dce1b8d"
	writeCodexRollout(t, codex, id, `"cli"`, "/project", "Revisar pagos")
	writeCodexRollout(t, codex, "01a23d0d-0000-7fb0-ab34-b9fc2dce1b8d", `{"subagent":{}}`, "/project", "subagente")
	writeCodexRollout(t, codex, "01a23d0d-1111-7fb0-ab34-b9fc2dce1b8d", `"exec"`, "/project", "exec")
	if err := os.WriteFile(filepath.Join(codex, "session_index.jsonl"),
		[]byte(`{"id":"`+id+`","thread_name":"Viejo"}`+"\n"+`{"id":"`+id+`","thread_name":"Pagos"}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}

	rows := filterConversations(scanConversations(cfg), "pagos", newAliasGuesser(cfg))
	if len(rows) != 1 {
		t.Fatalf("scan: %+v", rows)
	}
	c := rows[0]
	if c.conv.ID != id || !c.conv.Codex || c.conv.Title != "Pagos" || c.conv.First != "Revisar pagos" || c.cwd != "/project" || c.conv.Alias != "codex" {
		t.Fatalf("codex conversation: %+v cwd %q", c.conv, c.cwd)
	}
	if all := scanConversations(cfg); len(all) != 1 {
		t.Fatalf("exec runs and subagents must not be listed: %+v", all)
	}

	found := findConversations(id[:8], cfg)
	if len(found) != 1 || found[0].conv.ID != id || !found[0].conv.Codex || found[0].conv.Alias != "codex" {
		t.Fatalf("find by ID: %+v", found)
	}

	// Same agent: resumes in place.
	s, resuming, err := conversationSlot(Slot{Kind: kindClaude, Alias: "pagos", ClaudeAlias: "codex"}, found[0].conv, cfg)
	if err != nil || !resuming || s.SessionID != id || s.ClaudeAlias != "codex" {
		t.Fatalf("codex resume: %+v %v %v", s, resuming, err)
	}
	l := &Launcher{WS: "ws", Bin: "/cw", Cfg: cfg}
	argv, _ := l.claudeArgv(&s, true)
	if joined := strings.Join(argv, " "); !strings.Contains(joined, "resume "+id) {
		t.Fatalf("codex argv does not resume: %s", joined)
	}
	// Other agent: handed over through the resume skill.
	s, resuming, err = conversationSlot(Slot{Kind: kindClaude, Alias: "pagos", ClaudeAlias: "claude"}, found[0].conv, cfg)
	if err != nil || resuming || s.ClaudeAlias != "claude" || !strings.Contains(s.InitialMessage, id) || !strings.Contains(s.InitialMessage, "codex") {
		t.Fatalf("codex to claude handoff: %+v %v %v", s, resuming, err)
	}
}

func TestEndsWithRestartNotice(t *testing.T) {
	if !endsWithRestartNotice("Updating Codex…\n🎉 Update ran successfully! Please restart Codex.\n\n\n") {
		t.Fatal("notice at the end not seen")
	}
	if endsWithRestartNotice("Update ran successfully! Please restart Codex.\n" + strings.Repeat("line\n", 9)) {
		t.Fatal("old notice counted")
	}
}

// Codex exits after updating itself; cw starts it again on its conversation, but only for that
// exit: a later normal exit of the same pane stays dead even though the old notice is still on it.
func TestCodexRestartsAfterSelfUpdate(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux unavailable")
	}
	t.Setenv("CW_CONFIG_DIR", t.TempDir())
	t.Setenv("CW_DATA_DIR", t.TempDir())
	t.Setenv("SHELL", "")
	root := t.TempDir()
	log := filepath.Join(root, "runs")
	fake := filepath.Join(root, "codex")
	script := "#!/bin/sh\necho \"$@\" >> " + log + "\n" +
		"case \"$*\" in *resume*) echo 'Token usage: 1'; exit 0;; esac\n" +
		"echo 'Updating Codex...'; echo 'Update ran successfully! Please restart Codex.'; exit 0\n"
	if err := os.WriteFile(fake, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	cfg := defaultConfig()
	cfg.CodexCommand = fake
	if err := saveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	mux := Tmux{WS: "codex-update-" + shortID()}
	t.Cleanup(func() { _, _ = mux.Run("kill-server") })
	l := Launcher{Bin: "/cw", WS: mux.WS, Cfg: cfg}
	s := Slot{ID: newUUID(), Kind: kindClaude, ClaudeAlias: "codex", Alias: "codex", Cwd: root, SessionID: "codex-sid"}
	win, err := l.openSlot(mux, "test", true, &s, false)
	if err != nil {
		t.Fatal(err)
	}
	pane, _ := mux.Run("display", "-p", "-t", win, "#{pane_id}")
	waitDead := func() {
		t.Helper()
		for i := 0; i < 100; i++ {
			if d, _ := mux.Run("display", "-p", "-t", pane, "#{pane_dead}"); d == "1" {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatal("pane did not exit")
	}
	runs := func() []string {
		raw, _ := os.ReadFile(log)
		return strings.Split(strings.TrimSpace(string(raw)), "\n")
	}
	waitDead()
	if err := cmdDied([]string{mux.WS, pane}); err != nil {
		t.Fatal(err)
	}
	waitDead()
	if r := runs(); len(r) != 2 || !strings.Contains(r[1], "resume codex-sid") {
		t.Fatalf("not restarted on its conversation: %q", r)
	}
	if err := cmdDied([]string{mux.WS, pane}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	if r := runs(); len(r) != 2 {
		t.Fatalf("a normal exit was restarted: %q", r)
	}
}
