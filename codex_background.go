package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

var (
	codexTerminalFooter = regexp.MustCompile(`(?:^  | · )[1-9][0-9]* background terminals? running(?: · /ps.*)? *$`)
	tmuxPaneID          = regexp.MustCompile(`^%[0-9]+$`)
	codexWatchToken     = regexp.MustCompile(`^[0-9a-f-]{36}$`)
)

func codexBackgroundRunning(t Tmux, pane, pid, threadID string) bool {
	// The TUI also knows about terminals running through a remote executor.
	screen, err := t.Run("capture-pane", "-p", "-t", pane)
	if err == nil {
		lines := strings.Split(screen, "\n")
		for _, line := range lines[max(0, len(lines)-6):] {
			if codexTerminalFooter.MatchString(line) {
				return true
			}
		}
	}
	// On Linux and WSL, a popup or narrow pane can hide the footer while a local
	// command is still running. Codex adds CODEX_THREAD_ID to its tool processes.
	root, _ := strconv.Atoi(pid)
	return codexHasLocalCommands(root, threadID)
}

func codexHasLocalCommands(root int, threadID string) bool {
	procs := readProcSample()
	if procs[root] == nil {
		return false
	}
	children := make(map[int][]int)
	for pid, proc := range procs {
		children[proc.ppid] = append(children[proc.ppid], pid)
	}
	marker := []byte("CODEX_THREAD_ID=" + threadID)
	pending := children[root]
	for len(pending) > 0 {
		pid := pending[len(pending)-1]
		pending = append(pending[:len(pending)-1], children[pid]...)
		env, _ := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "environ"))
		for variable := range bytes.SplitSeq(env, []byte{0}) {
			if bytes.Equal(variable, marker) {
				return true
			}
		}
	}
	return false
}

func startCodexBackgroundWatch(t Tmux, pane, pid, threadID, token string) bool {
	bin, err := os.Executable()
	if err != nil {
		return false
	}
	cmd := exec.Command(bin, "_codex-background", t.WS, pane, pid, threadID, token)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	for _, variable := range os.Environ() {
		if !strings.HasPrefix(variable, "CODEX_THREAD_ID=") {
			cmd.Env = append(cmd.Env, variable)
		}
	}
	if err := cmd.Start(); err != nil {
		return false
	}
	_ = cmd.Process.Release()
	return true
}

func cmdCodexBackground(args []string) error {
	if len(args) != 5 || validWorkspaceName(args[0]) != nil {
		return nil
	}
	t := Tmux{WS: args[0]}
	pane, pid, threadID, token := args[1], args[2], args[3], args[4]
	// These values are interpolated into tmux formats and command strings below.
	if n, err := strconv.Atoi(pid); err != nil || n <= 0 || !tmuxPaneID.MatchString(pane) || !codexWatchToken.MatchString(token) {
		return nil
	}
	for checkCodexBackground(t, pane, pid, threadID, token) {
		time.Sleep(time.Second)
	}
	return nil
}

// Return true while this Stop is still current and there is work left to check.
func checkCodexBackground(t Tmux, pane, pid, threadID, token string) bool {
	lock, err := soundHookLock(t.WS, pane)
	if err != nil {
		return false
	}
	defer lock.Close()
	// A new turn, closed pane, or replaced Codex process supersedes this Stop.
	guard := fmt.Sprintf("#{&&:#{==:#{@cw_codex_watch},%s},#{&&:#{==:#{pane_pid},%s},#{&&:#{==:#{@cw_status},busy},#{?pane_dead,0,1}}}}", token, pid)
	state, err := t.Run("display", "-p", "-t", pane, guard+sep+"#{@cw_sid}")
	if err != nil || state != "1"+sep+threadID {
		return false
	}
	if codexBackgroundRunning(t, pane, pid, threadID) {
		return true
	}
	// Recheck the pane atomically with the update so a respawn during the scan
	// cannot change the replacement session's status.
	finish := fmt.Sprintf("set -p -t %s @cw_status idle ; set -pu -t %s @cw_codex_watch ; display -p done", pane, pane)
	if updated, err := t.Run("if", "-F", "-t", pane, guard, finish); err == nil && updated == "done" {
		afterHookStatus(t, pane, statusBusy, "Stop", statusIdle, nil)
	}
	return false
}
