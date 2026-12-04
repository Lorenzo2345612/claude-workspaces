package main

import (
	"testing"
	"time"
)

func TestCodexBackgroundWatchCompletesOnlyCurrentTurn(t *testing.T) {
	isolateNotifications(t)
	mux, pane := notificationFixture(t, "codex-background-"+shortID(), newUUID())
	run := func(args ...string) string {
		t.Helper()
		value, err := mux.Run(args...)
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	run("respawn-pane", "-k", "-t", pane, "sh", "-c", `
		printf '\033[999;1H  2 background terminals running · /ps to view · /stop to close'
		read -r ignored
		printf '\033[2J\033[H'
		exec sleep 300
	`)
	const thread = "codex-thread"
	pid := run("display", "-p", "-t", pane, "#{pane_pid}")
	watch := newUUID()
	run("set", "-p", "-t", pane, "@cw_status", statusBusy, ";",
		"set", "-p", "-t", pane, "@cw_sid", thread, ";",
		"set", "-p", "-t", pane, "@cw_codex_watch", watch)
	status := func() string { return run("display", "-p", "-t", pane, "#{@cw_status}") }
	waitForActivity := func(want bool) {
		t.Helper()
		for deadline := time.Now().Add(3 * time.Second); ; {
			if codexBackgroundRunning(mux, pane, pid, thread) == want {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("background activity did not become %t", want)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}

	waitForActivity(true)
	if !checkCodexBackground(mux, pane, pid, thread, watch) || status() != statusBusy || len(unreadList(t)) != 0 {
		t.Fatal("active terminals should keep the session busy without a completion notice")
	}
	run("send-keys", "-t", pane, "Enter")
	waitForActivity(false)
	nextWatch := newUUID()
	run("set", "-p", "-t", pane, "@cw_codex_watch", nextWatch)
	if checkCodexBackground(mux, pane, pid, thread, watch) || status() != statusBusy || len(unreadList(t)) != 0 {
		t.Fatal("an old watcher changed the state of a newer turn")
	}
	if checkCodexBackground(mux, pane, pid, thread, nextWatch) || status() != statusIdle {
		t.Fatal("the session did not go idle after the last terminal finished")
	}
	checkCodexBackground(mux, pane, pid, thread, nextWatch)
	if list := unreadList(t); len(list) != 1 || list[0].Kind != "completion" {
		t.Fatal("expected one completion notice", list)
	}
}
