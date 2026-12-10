package main

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// codexRestartNotice is what Codex prints when it exits after updating itself; it does not start
// again on its own.
const codexRestartNotice = "Please restart Codex"

// paneDiedHook is the tmux hook that reacts to a session whose process exited (agent panes keep
// their place with remain-on-exit, so tmux reports them as dead instead of closing them).
func paneDiedHook(bin, ws string) string {
	return fmt.Sprintf(`set-hook -g pane-died { run-shell -b "'%s' _died %s '#{hook_pane}' || true" }`, bin, ws)
}

// cmdDied handles a pane whose process exited: _died <ws> <pane>. A Codex session that exited to
// finish its own update is started again, resuming its conversation; anything else stays dead
// until the user reopens it.
func cmdDied(args []string) error {
	if len(args) != 2 {
		return errors.New("uso: _died <ws> <panel>")
	}
	ws, pane := args[0], args[1]
	t := Tmux{WS: ws}
	out, err := t.Run("display", "-p", "-t", pane, strings.Join([]string{"#{@cw_kind}", "#{@cw_claude_alias}",
		"#{pane_dead}", "#{pane_dead_status}", "#{history_size}", "#{cursor_y}", "#{@cw_died_mark}"}, sep))
	if err != nil {
		return err
	}
	f := strings.Split(out, sep)
	if len(f) != 7 || f[0] != kindClaude || f[2] != "1" || f[3] != "0" {
		return nil
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	if !cfg.claudeAlias(f[1]).isCodex() {
		return nil
	}
	// Read only what this run printed: the pane keeps the output of earlier runs, and the notice
	// of an earlier update must not restart a session the user quit on purpose.
	history := atoiDefault(f[4], 0)
	start := -200
	if mark := atoiDefault(f[6], -1); mark >= 0 {
		start = max(start, mark-history)
	}
	screen, err := t.Run("capture-pane", "-p", "-J", "-S", strconv.Itoa(start), "-t", pane)
	if err != nil || !endsWithRestartNotice(screen) {
		return err
	}
	mark := history + atoiDefault(f[5], 0) + 1 // the first line the next run prints on
	if err := respawnSlot(ws, pane, false); err != nil {
		return err
	}
	_, err = t.Run("set", "-p", "-t", pane, "@cw_died_mark", strconv.Itoa(mark))
	return err
}

// endsWithRestartNotice reports whether Codex's update notice is among the last lines it printed.
func endsWithRestartNotice(screen string) bool {
	lines := strings.Split(strings.TrimRight(screen, " \n"), "\n")
	seen := 0
	for i := len(lines) - 1; i >= 0 && seen < 8; i-- {
		if strings.TrimSpace(lines[i]) == "" {
			continue
		}
		seen++
		if strings.Contains(lines[i], codexRestartNotice) {
			return true
		}
	}
	return false
}
