package main

import (
	"fmt"
	"sort"
	"time"
)

// Session history stores launch metadata for conversations CW has opened in this workspace.
// The agents keep the actual transcripts in their own storage.
type sessionHistoryEntry struct {
	Slot   Slot      `json:"slot"`
	Agent  string    `json:"agent"`
	Tab    string    `json:"tab"`
	TabDir string    `json:"tab_dir"`
	At     time.Time `json:"at"`
}

func (e sessionHistoryEntry) key() string { return e.Agent + ":" + e.Slot.SessionID }

func sessionHistory(w *Workspace, cfg Config) []sessionHistoryEntry {
	previous, _ := loadWorkspace(w.Name)
	list := make([]sessionHistoryEntry, 0)
	index := map[string]int{}
	aliases := map[string]string{}
	for _, a := range cfg.claudeAliases() {
		agent := "claude"
		if a.isCodex() {
			agent = "codex"
		}
		aliases[a.Name] = agent
	}
	add := func(e sessionHistoryEntry) {
		key := e.key()
		if i, ok := index[key]; ok {
			if e.Slot.ID == list[i].Slot.ID {
				e.At = list[i].At
			}
			list[i] = e
			return
		}
		index[key] = len(list)
		list = append(list, e)
	}
	record := func(saved *Workspace) {
		for _, tab := range saved.Tabs {
			for _, s := range tab.Slots {
				if s.Kind != kindClaude || s.SessionID == "" {
					continue
				}
				if s.ClaudeAlias == "" {
					s.ClaudeAlias = builtinAlias
				}
				agent := aliases[s.ClaudeAlias]
				if agent == "" {
					// Preserve the known agent if its alias has since been removed.
					for _, candidate := range []string{"codex", "claude"} {
						if _, ok := index[candidate+":"+s.SessionID]; ok {
							agent = candidate
							break
						}
					}
					if agent == "" {
						agent = "claude"
					}
				}
				s.Status, s.Suspended, s.View, s.Parent = statusIdle, false, 0, ""
				add(sessionHistoryEntry{s, agent, tab.Title, tab.Dir, saved.SavedAt})
			}
		}
	}
	// Include the last backup when upgrading a workspace that has no history yet.
	if previous == nil || len(previous.History) == 0 {
		if backup, err := readWorkspace(workspaceFile(w.Name) + ".bak"); err == nil {
			for _, e := range backup.History {
				add(e)
			}
			record(backup)
		}
	}
	if previous != nil {
		for _, e := range previous.History {
			add(e)
		}
		record(previous)
	}
	record(w)
	sort.SliceStable(list, func(i, j int) bool { return list[i].At.After(list[j].At) })
	return list
}

func currentSessionHistory(t Tmux, cfg Config, app bool) ([]sessionHistoryEntry, map[string]string, error) {
	w, err := captureWorkspace(t, app)
	if err != nil {
		return nil, nil, err
	}
	w.SavedAt = time.Now()
	open := map[string]string{}
	for _, tab := range w.Tabs {
		for _, s := range tab.Slots {
			if s.Kind == kindClaude && s.SessionID != "" {
				agent := "claude"
				if cfg.claudeAlias(s.ClaudeAlias).isCodex() {
					agent = "codex"
				}
				open[agent+":"+s.SessionID] = s.ID
			}
		}
	}
	return sessionHistory(w, cfg), open, nil
}

func (e sessionHistoryEntry) resumeSlot(l *Launcher) (Slot, error) {
	s := e.Slot
	a := l.Cfg.claudeAlias(s.ClaudeAlias)
	if a.Name != s.ClaudeAlias || a.isCodex() != (e.Agent == "codex") {
		return Slot{}, fmt.Errorf("el alias %q de esta conversación ya no está configurado", s.ClaudeAlias)
	}
	if !a.isCodex() {
		if path, _ := l.Cfg.claudeTranscript(s.SessionID, a); path == "" {
			return Slot{}, fmt.Errorf("no se encontró el historial de Claude para %s", s.Alias)
		}
	}
	if err := l.checkAgentExecutable(a, s.Cwd); err != nil {
		return Slot{}, err
	}
	s.ID = newUUID()
	return s, nil
}
