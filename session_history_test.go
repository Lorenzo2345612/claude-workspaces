package main

import (
	"os"
	"os/exec"
	"slices"
	"testing"
	"time"
)

func TestSessionHistorySurvivesClosureAndKeepsBothAgents(t *testing.T) {
	isolateUsage(t)
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux no disponible")
	}
	t.Setenv("CW_WS", "")
	dir := t.TempDir()
	mux := Tmux{WS: "session-history-" + shortID()}
	t.Cleanup(func() { _, _ = mux.Run("kill-server") })
	source := Slot{ID: newUUID(), Kind: kindClaude, ClaudeAlias: "claude", SessionID: "old-claude", Alias: "Proyecto", Cwd: dir}
	w := &Workspace{Name: mux.WS, SavedAt: time.Now().Add(-time.Hour), Tabs: []Tab{{Title: "Proyecto", Dir: dir, Slots: []Slot{source}}}}
	if err := saveWorkspace(w); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(workspaceFile(mux.WS), workspaceFile(mux.WS)+".bak"); err != nil {
		t.Fatal(err)
	}
	if _, err := mux.createWindow(windowSpec{session: "project", first: true, name: "shell", slot: Slot{Cwd: dir},
		argv: []string{"sleep", "300"}}); err != nil {
		t.Fatal(err)
	}
	destination := source
	destination.ClaudeAlias, destination.SessionID = "codex", "new-codex"
	win, err := mux.createWindow(windowSpec{session: "project", name: destination.Alias, slot: destination, argv: []string{"sleep", "300"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := cmdSave(mux.WS, true); err != nil {
		t.Fatal(err)
	}
	if _, err := mux.Run("kill-window", "-t", win); err != nil {
		t.Fatal(err)
	}
	if err := cmdSave(mux.WS, true); err != nil {
		t.Fatal(err)
	}
	saved, err := loadWorkspace(mux.WS)
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, entry := range saved.History {
		keys = append(keys, entry.key())
	}
	if !slices.Equal(keys, []string{"codex:new-codex", "claude:old-claude"}) {
		t.Fatal("history lost or duplicated a conversation", keys)
	}
	cfg := defaultConfig()
	cfg.CodexCommand = "sh"
	launcher, err := newLauncher(mux.WS, cfg)
	if err != nil {
		t.Fatal(err)
	}
	slot, err := saved.History[0].resumeSlot(launcher)
	if err != nil {
		t.Fatal(err)
	}
	argv, _ := launcher.claudeArgv(&slot, true)
	if !slices.Equal(argv[:3], []string{"sh", "resume", destination.SessionID}) {
		t.Fatal("history did not open a native Codex conversation", argv)
	}
}
