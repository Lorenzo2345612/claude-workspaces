package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCleanAgentExitRetainsSavedSlot(t *testing.T) {
	for _, mode := range []string{"terminal", "app"} {
		t.Run(mode, func(t *testing.T) {
			isolateUsage(t)
			if _, err := exec.LookPath("tmux"); err != nil {
				t.Skip("tmux no disponible")
			}
			mux := Tmux{WS: "clean-exit-" + shortID()}
			t.Cleanup(func() { _, _ = mux.Run("kill-server") })
			s := Slot{ID: newUUID(), Kind: kindClaude, Alias: "reabrir", Cwd: t.TempDir(), SessionID: "real-id"}
			session := "test"
			if mode == "app" {
				session = slotSession(s.ID)
			}
			win, err := mux.createWindow(windowSpec{session: session, first: true, slot: s, name: s.Alias,
				display: statusBusy, argv: []string{"sh", "-c", "exit 0"}})
			if err != nil {
				t.Fatal(err)
			}
			if mode == "app" {
				if _, err := mux.Run("set", "-g", optAppMode, "1"); err != nil {
					t.Fatal(err)
				}
				if err := mux.storeLayout(&appLayout{Tabs: []*appTab{{ID: "tab", Dir: s.Cwd,
					Views: []*appView{{ID: "view", Slots: []string{s.ID}}}}}}); err != nil {
					t.Fatal(err)
				}
			}
			waitForCleanExit(t, mux, win)
			if err := cmdSave(mux.WS, true); err != nil {
				t.Fatal(err)
			}
			saved, err := loadWorkspace(mux.WS)
			if err != nil {
				t.Fatal(err)
			}
			slots := saved.Tabs[0].Slots
			if len(slots) != 1 || slots[0].ID != s.ID || slots[0].SessionID != s.SessionID || slots[0].Status != statusIdle {
				t.Fatal("clean exit lost the session or saved it as working", slots)
			}
		})
	}
}

func waitForCleanExit(t *testing.T, mux Tmux, target string) {
	t.Helper()
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		status, err := mux.Run("display", "-p", "-t", target, "#{pane_dead}|#{pane_dead_status}")
		if err != nil {
			t.Fatal(err)
		}
		if status == "1|0" || status == "1|" {
			return
		}
		if strings.HasPrefix(status, "1|") {
			t.Fatalf("agent exited with status %s", status)
		}
	}
	state, _ := mux.Run("display", "-p", "-t", target, "#{pane_dead}|#{pane_dead_status}|#{pane_start_command}|#{pane_current_command}")
	t.Fatal("agent did not exit with its pane intact", state)
}

func TestQuotaSwitchOnlyRestartsBlockedResumableClaude(t *testing.T) {
	isolateUsage(t)
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux no disponible")
	}
	dir := t.TempDir()
	cfg := defaultConfig()
	cfg.ClaudeCommand = filepath.Join(dir, "claude")
	cfg.ClaudeAliases = []ClaudeAlias{{Name: "other", Env: []string{"CLAUDE_CONFIG_DIR=" + filepath.Join(dir, "other")}}}
	if err := os.WriteFile(cfg.ClaudeCommand, []byte("#!/bin/sh\nprintf '%s\\n' \"$1\"\nexec sleep 300\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := saveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	project := filepath.Join(claudeConfigDir(), "projects", "test")
	if err := os.MkdirAll(project, 0700); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"blocked", "working"} {
		if err := os.WriteFile(filepath.Join(project, id+".jsonl"), []byte("{}\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	mux := Tmux{WS: "quota-exit-" + shortID()}
	t.Cleanup(func() { _, _ = mux.Run("kill-server") })
	open := func(id string, first bool, script string) string {
		t.Helper()
		slot := Slot{ID: newUUID(), Kind: kindClaude, Cwd: dir, Alias: id, SessionID: id, ClaudeAlias: "claude"}
		win, err := mux.createWindow(windowSpec{session: "test", first: first, slot: slot, name: id,
			display: statusBusy, argv: []string{"sh", "-c", script}})
		if err != nil {
			t.Fatal(err)
		}
		return win
	}
	const limitThenExit = "printf 'You have hit your limit\\n'; sleep 0.3; exit 0"
	blocked := open("blocked", true, limitThenExit)
	missing := open("no-history", false, limitThenExit)
	working := open("working", false, "exec sleep 300")
	waitForCleanExit(t, mux, blocked)
	waitForCleanExit(t, mux, missing)

	accounts := []accountUsage{{Aliases: []string{"other"}, Session: &usageWindow{Pct: 15}}}
	autoSwitchWorkspace(mux.WS, cfg, accounts, map[string]bool{"claude": true})
	state := func(target string) string {
		t.Helper()
		s, err := mux.Run("display", "-p", "-t", target, "#{@cw_claude_alias}|#{@cw_sid}|#{pane_dead}")
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	if got := state(blocked); got != "other|blocked|0" {
		screen, _ := mux.Run("capture-pane", "-p", "-t", blocked, "-S", "-40")
		t.Fatal("blocked session did not resume its original conversation", got, screen)
	}
	if got := state(working); got != "claude|working|0" {
		t.Fatal("restarted a session that never reported a limit", got)
	}
	if got := state(missing); got != "claude|no-history|1" {
		t.Fatal("restarted a session without a transcript", got)
	}
	command, _ := mux.Run("display", "-p", "-t", blocked, "#{pane_start_command}")
	if !strings.Contains(command, "--resume") {
		t.Fatal("quota switch did not request a native resume")
	}
}
