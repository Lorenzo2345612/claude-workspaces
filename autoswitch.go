package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// When a Claude account runs out of quota (its 5-hour or weekly window at 100 %), the sessions
// it leaves stuck move to an alias of another account that still has quota: they restart in
// their conversation and get the continue message. On by default; see Config.AutoSwitchAlias.

const quotaCheckEvery = 55 * time.Second

// limitMessageRe recognises Claude Code's notice that the account hit its limit.
var limitMessageRe = regexp.MustCompile(`(?i)(limit (reached|exceeded)|hit your (\w+ )?limit|l[ií]mite (de uso )?(alcanzado|agotado)|out of (extra )?usage)`)

// quotaTick runs the check at most once every quotaCheckEvery across every cw process (the app's
// server and the terminal workspaces' autosave both call it).
func quotaTick() {
	cfg, err := loadConfig()
	if err != nil || !cfg.autoSwitchAlias() {
		return
	}
	lock, err := usageLock("quota-check.lock", true)
	if err != nil {
		return
	}
	defer lock.Close()
	stamp := filepath.Join(runDir(), "quota-check")
	if st, err := os.Stat(stamp); err == nil && time.Since(st.ModTime()) < quotaCheckEvery {
		return
	}
	_ = writeFileAtomic(stamp, []byte(time.Now().Format(time.RFC3339)))
	accounts := claudeLimits(cfg)
	out := map[string]bool{} // alias → its account is out of quota
	anyOut := false
	for _, a := range accounts {
		if a.outOfQuota() {
			anyOut = true
			for _, n := range a.Aliases {
				out[n] = true
			}
		}
	}
	if !anyOut {
		return
	}
	for _, ws := range runningWorkspaces() {
		// CW_QUOTA_WS limits the check to some workspaces (tests must not touch the user's own).
		if only := os.Getenv("CW_QUOTA_WS"); only != "" && !strings.Contains(","+only+",", ","+ws+",") {
			continue
		}
		autoSwitchWorkspace(ws, cfg, accounts, out)
	}
}

func (a accountUsage) outOfQuota() bool {
	return a.External == "" && a.Err == "" &&
		((a.Session != nil && a.Session.Pct >= 100) || (a.Week != nil && a.Week.Pct >= 100))
}

// claudeLimits is claudeUsage without the token count: only the windows of each account.
func claudeLimits(cfg Config) []accountUsage {
	return claudeUsageWith(cfg, false)
}

// autoSwitchWorkspace moves the stuck sessions of one workspace off the exhausted accounts.
func autoSwitchWorkspace(ws string, cfg Config, accounts []accountUsage, out map[string]bool) {
	t := Tmux{WS: ws}
	rows, err := t.Lines("list-panes", "-a", "-F", strings.Join([]string{"#{pane_id}", "#{@cw_kind}", "#{@cw_alias}",
		"#{@cw_claude_alias}", "#{@cw_status}"}, sep))
	if err != nil {
		return
	}
	var notes []string
	for _, r := range rows {
		if len(r) != 5 || r[1] != kindClaude || r[4] == statusSleeping {
			continue
		}
		pane, name, current := r[0], r[2], cfg.claudeAlias(r[3])
		if current.isCodex() || !out[current.Name] {
			continue
		}
		target := bestAliasWithQuota(cfg, current.Name, accounts, out)
		if target != "" && switchForQuota(t, pane, cfg, current.Name, target) {
			notes = append(notes, fmt.Sprintf("%s: %s → %s", name, current.Name, target))
		}
	}
	if len(notes) == 0 {
		return
	}
	msg := "Sin cuota: " + strings.Join(notes, " · ")
	_, _ = t.Run("display-message", "-d", "10000", "cw · "+msg)
	if data, err := json.Marshal(map[string]any{"at": time.Now().Unix(), "text": msg}); err == nil {
		_, _ = t.Run("set", "-g", optNotice, string(data))
	}
	saveNow(ws)
}

func switchForQuota(t Tmux, pane string, cfg Config, current, target string) bool {
	lock, err := soundHookLock(t.WS, pane)
	if err != nil {
		return false
	}
	defer lock.Close()
	source, err := paneSlot(t, pane)
	if err != nil || source.Kind != kindClaude || source.Suspended || source.Status == statusSleeping ||
		cfg.claudeAlias(source.ClaudeAlias).Name != current {
		return false
	}
	capture := []string{"capture-pane", "-p", "-t", pane}
	if dead, _ := t.Run("display", "-p", "-t", pane, "#{pane_dead}"); dead == "1" {
		// tmux replaces the visible screen of a dead pane with its exit message.
		capture = append(capture, "-S", "-40")
	}
	screen, err := t.Run(capture...)
	if err != nil || !limitMessageRe.MatchString(screen) {
		return false
	}
	alias := cfg.claudeAlias(target)
	if path, _ := cfg.claudeTranscript(source.SessionID, alias); path == "" {
		return false
	}
	cfg.LazyStart = false
	l, err := newLauncher(t.WS, cfg)
	if err != nil || l.checkAgentExecutable(alias, source.Cwd) != nil {
		return false
	}
	if err := cmdSave(t.WS, true); err != nil {
		return false
	}
	next := source
	next.ClaudeAlias, next.Status = target, statusBusy
	if err := t.respawnPane(pane, l.slotSpec("", false, &next, true)); err != nil {
		_ = t.setSlotOptions(pane, windowSpec{slot: source, name: source.Alias, display: source.Status})
		return false
	}
	return true
}

const optNotice = "@cw_notice" // the last event the app's window should show ({"at", "text"})

// bestAliasWithQuota picks the alias to move a session to: one whose account has quota and is
// not another provider, preferring the same kind of launch (the same arguments, e.g. both skip
// permissions) and then the account with the most room left.
func bestAliasWithQuota(cfg Config, from string, accounts []accountUsage, out map[string]bool) string {
	src := cfg.claudeAlias(from)
	account := map[string]accountUsage{}
	for _, a := range accounts {
		for _, n := range a.Aliases {
			account[n] = a
		}
	}
	type cand struct {
		name  string
		score int
		used  float64
	}
	var cands []cand
	for _, a := range cfg.claudeAliases() {
		acc, ok := account[a.Name]
		if !ok || a.isCodex() || out[a.Name] || acc.outOfQuota() || acc.External != "" || acc.Err != "" || a.Name == from {
			continue
		}
		c := cand{name: a.Name}
		if strings.Join(a.Args, " ") == strings.Join(src.Args, " ") {
			c.score += 2
		}
		if strings.Contains(a.Name, "yolo") == strings.Contains(src.Name, "yolo") {
			c.score++
		}
		if acc.Session != nil {
			c.used = acc.Session.Pct
		}
		cands = append(cands, c)
	}
	if len(cands) == 0 {
		return ""
	}
	sort.SliceStable(cands, func(i, j int) bool {
		if cands[i].score != cands[j].score {
			return cands[i].score > cands[j].score
		}
		return cands[i].used < cands[j].used
	})
	return cands[0].name
}

// dialogOpenRe recognises the footer of the dialogs Claude Code waits on (a permission, a
// question, an MCP form).
var dialogOpenRe = regexp.MustCompile(`(?i)(esc to cancel|enter to select|enter to confirm|do you want to)`)

// settleWaiting clears the "asking" state of sessions whose dialog is gone. Cancelling a dialog
// with Esc fires no hook, so without this the session would keep asking forever.
func settleWaiting(ws string) {
	t := Tmux{WS: ws}
	rows, err := t.Lines("list-panes", "-a", "-F", "#{pane_id}"+sep+"#{@cw_status}"+sep+"#{session_name}")
	if err != nil {
		return
	}
	for _, r := range rows {
		if len(r) != 3 || r[1] != statusWaiting {
			continue
		}
		text, err := t.Run("capture-pane", "-p", "-t", r[0])
		if err != nil || dialogOpenRe.MatchString(text) {
			continue
		}
		// Read the state again: a hook may have changed it while the screen was captured.
		if cur, _ := t.Run("display", "-p", "-t", r[0], "#{@cw_status}"); cur == statusWaiting {
			_, _ = t.Run("set", "-p", "-t", r[0], "@cw_status", statusIdle)
			refreshTabLabel(t, r[2])
		}
	}
}
