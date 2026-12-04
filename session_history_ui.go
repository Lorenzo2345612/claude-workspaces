package main

import "strings"

func uiSessionHistory(ws string) error {
	t := Tmux{WS: ws}
	client, session, err := currentClient(t)
	if err != nil {
		return err
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	list, open, err := currentSessionHistory(t, cfg, false)
	if err != nil {
		return err
	}
	if len(list) == 0 {
		pause("Aquí aparecerán las conversaciones de Claude y Codex que abras en este workspace.")
		return nil
	}
	byKey := map[string]sessionHistoryEntry{}
	where := map[string]string{}
	var choices []foundConv
	for _, e := range list {
		byKey[e.key()] = e
		if open[e.key()] != "" {
			where[e.Slot.SessionID] = e.Tab
		}
		choices = append(choices, foundConv{conv: recentConv{
			ID: e.Slot.SessionID, Title: e.Slot.Alias, Alias: e.Agent, Modified: e.At,
		}, cwd: e.Slot.Cwd, search: strings.ToLower(strings.Join([]string{e.Slot.SessionID, e.Slot.Alias, e.Agent, e.Slot.ClaudeAlias, e.Tab, e.Slot.Cwd}, " "))})
	}
	choice, err := pickConversationList("Busca por sesión, agente, pestaña, carpeta o ID.", "Retomar", where, nil, func(query string) []foundConv {
		query = strings.ToLower(strings.TrimSpace(query))
		var matches []foundConv
		for _, row := range choices {
			if strings.Contains(row.search, query) {
				matches = append(matches, row)
			}
		}
		return matches
	})
	if err != nil || choice == nil {
		return err
	}
	e := byKey[choice.conv.Alias+":"+choice.conv.ID]
	lock, err := usageLock("session-history-open-"+ws+".lock", false)
	if err != nil {
		return err
	}
	defer lock.Close()
	for _, row := range listSessionRows(t) {
		if row.slot.Kind == kindClaude && row.slot.SessionID == e.Slot.SessionID &&
			cfg.claudeAlias(row.slot.ClaudeAlias).isCodex() == (e.Agent == "codex") {
			_, err := t.Run("switch-client", "-c", client, "-t", row.session, ";", "select-window", "-t", row.windowID, ";", "select-pane", "-t", row.paneID)
			return err
		}
	}
	l, err := newLauncher(ws, cfg)
	if err != nil {
		return err
	}
	slot, err := e.resumeSlot(l)
	if err != nil {
		return err
	}
	rows, _ := t.Lines("list-sessions", "-F", "#{session_name}"+sep+"#{@cw_title}"+sep+"#{@cw_dir}")
	for _, row := range rows {
		if len(row) == 3 && row[1] == e.Tab && row[2] == e.TabDir {
			session = row[0]
			break
		}
	}
	if err := openInTab(ws, session, slot, true); err != nil {
		return err
	}
	_, err = t.Run("switch-client", "-c", client, "-t", session)
	return err
}
