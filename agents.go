package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// Codex is a separate CLI, not a Claude-compatible wrapper such as claude-codex.
func (a ClaudeAlias) isCodex() bool {
	return filepath.Base(a.Command) == "codex" || (a.Command == "" && a.Name == "codex")
}

func (a ClaudeAlias) codexCommand(configured string) string {
	if a.Command != "" && a.Command != "codex" {
		return expandHome(a.Command)
	}
	if configured != "" {
		return expandHome(configured)
	}
	return "codex"
}

func handoffSlot(source Slot, target string, cfg Config, selected ...string) (Slot, error) {
	if source.Kind != kindClaude || (source.SessionID == "" && source.Transfer == nil) {
		return Slot{}, errors.New("la sesión aún no tiene un ID de conversación; inicia una conversación antes de retomarla")
	}
	if target != "claude" && target != "codex" {
		return Slot{}, errors.New("agente desconocido")
	}
	current := cfg.claudeAlias(source.ClaudeAlias)
	origin := "claude"
	if current.isCodex() {
		origin = "codex"
	}
	skill, alias := cfg.ResumeClaudeSkill, ""
	if target == "codex" {
		skill, alias = cfg.ResumeCodexSkill, "codex"
	} else {
		preferred := cfg.claudeAlias(cfg.defaultAlias())
		if !preferred.isCodex() {
			alias = preferred.Name
		} else {
			for _, a := range cfg.claudeAliases() {
				if !a.isCodex() {
					alias = a.Name
					break
				}
			}
		}
	}
	if len(selected) > 0 {
		alias = selected[0]
		valid := false
		for _, a := range cfg.claudeAliases() {
			if a.Name == alias && a.isCodex() == (target == "codex") {
				valid = true
				break
			}
		}
		if !valid {
			return Slot{}, fmt.Errorf("elige un alias válido de %s", target)
		}
	}
	if alias == "" {
		return Slot{}, errors.New("configura un alias de Claude para retomar")
	}
	next := Slot{Kind: kindClaude, Alias: source.Alias + " · " + target, Cwd: source.Cwd,
		ClaudeAlias: alias, Status: statusIdle, Parent: source.Parent}
	if transfer := source.Transfer; transfer != nil && transfer.Agent == target {
		hasConversation := source.SessionID != ""
		if hasConversation && origin == "claude" {
			path, _ := cfg.claudeTranscript(source.SessionID, current)
			hasConversation = path != ""
		}
		if !hasConversation {
			next.SessionID, next.Args = transfer.SessionID, transfer.Args
			return next, nil
		}
	}
	if source.SessionID == "" {
		return Slot{}, errors.New("la sesión aún no tiene un ID de conversación; inicia una conversación antes de retomarla")
	}
	skill = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(skill), "/$"))
	if skill == "" {
		return Slot{}, fmt.Errorf("configura la skill para retomar con %s en Configuración", target)
	}
	prefix := "/"
	if target == "codex" {
		prefix = "$"
	}
	skill = prefix + skill
	next.InitialMessage = fmt.Sprintf("%s retoma la sesión de %s con id %s", skill, origin, source.SessionID)
	next.Transfer = &agentTransfer{Agent: origin, SessionID: source.SessionID, Args: source.Args, Message: next.InitialMessage}
	return next, nil
}

// Inline TOML overrides register cw's lifecycle hooks without editing the project.
// Codex asks the user to trust these hooks through /hooks on first use.
func (l *Launcher) codexArgv(s *Slot, a ClaudeAlias, resuming bool) ([]string, string) {
	s.ClaudeAlias = a.Name
	rest := append([]string{}, a.Args...)
	if resuming && s.SessionID != "" {
		rest = append(rest, "resume", s.SessionID)
	}
	rest = append(rest, l.Cfg.CodexArgs...)
	rest = append(rest, s.Args...)
	// The CLI passes the pane's environment to hooks. Keep the definition stable
	// across panes and workspaces so Codex can reuse the user's trust decision.
	hook := strconv.Quote(shQuote(l.Bin) + " _hook")
	for _, event := range []string{"SessionStart", "UserPromptSubmit", "PermissionRequest", "PreToolUse", "PostToolUse", "Stop"} {
		matcher := ""
		if event == "PreToolUse" {
			matcher = "matcher=\"AskUserQuestion|request_user_input\","
		}
		rest = append(rest, "-c", "hooks."+event+"=[{"+matcher+"hooks=[{type=\"command\",command="+hook+",timeout=5}]}]")
	}
	display := statusIdle
	if s.InitialMessage != "" {
		rest = append(rest, "--", s.InitialMessage)
	} else if s.SessionID == "" && s.Transfer != nil {
		rest = append(rest, "--", s.Transfer.Message)
	} else if resuming && s.SessionID != "" && s.wasWorking() && l.Cfg.ContinueMessage != "" {
		rest = append(rest, "--", l.Cfg.ContinueMessage)
		display = statusBusy
	}
	argv := append([]string{a.codexCommand(l.Cfg.CodexCommand)}, rest...)
	argv = l.unsetOtherAliasVars(a, argv)
	if s.Suspended || (resuming && display != statusBusy && l.Cfg.LazyStart) {
		display = statusSleeping
		argv = append([]string{l.Bin, "_wait", l.WS, s.Alias, "--"}, argv...)
	}
	return argv, display
}

func checkAgentAlias(cfg Config, old, next string) error {
	if cfg.claudeAlias(old).isCodex() != cfg.claudeAlias(next).isCodex() {
		return errors.New("para cambiar de agente usa Retomar con Codex o Retomar con Claude")
	}
	return nil
}

func (c Config) aliasForAgent(agent, preferred string) string {
	for _, a := range c.claudeAliases() {
		if a.Name == preferred && a.isCodex() == (agent == "codex") {
			return a.Name
		}
	}
	for _, a := range c.claudeAliases() {
		if a.isCodex() == (agent == "codex") {
			return a.Name
		}
	}
	return ""
}

func (c Config) newAgentSlot(kind, alias string) (string, string, error) {
	if kind == "codex" {
		if alias == "" {
			alias = c.aliasForAgent("codex", c.defaultAlias())
		}
		if alias == "" || !c.claudeAlias(alias).isCodex() {
			return "", "", errors.New("elige un alias de Codex")
		}
		return kindClaude, alias, nil
	}
	return kind, alias, nil
}

func (l *Launcher) checkAgentExecutable(a ClaudeAlias, dir string) error {
	command := a.Command
	if a.isCodex() {
		command = a.codexCommand(l.Cfg.CodexCommand)
	} else if a.ViaShell {
		command = os.Getenv("SHELL")
	} else if command == "" {
		command = l.ClaudeBin
	}
	if strings.ContainsRune(command, os.PathSeparator) && !filepath.IsAbs(command) {
		command = filepath.Join(dir, command)
	}
	if _, err := exec.LookPath(command); err != nil {
		return fmt.Errorf("no encuentro el ejecutable %q: %w", command, err)
	}
	return nil
}

// replaceAgentPane changes the process in place. Slot, pane, view and display name stay stable.
func replaceAgentPane(t Tmux, pane, target, alias string, cfg Config) (Slot, error) {
	lock, err := soundHookLock(t.WS, pane)
	if err != nil {
		return Slot{}, err
	}
	defer lock.Close()
	source, err := paneSlot(t, pane)
	if err != nil {
		return Slot{}, err
	}
	next, err := handoffSlot(source, target, cfg, alias)
	if err != nil {
		return Slot{}, err
	}
	next.ID, next.Alias, next.View = source.ID, source.Alias, source.View
	cfg.LazyStart = false
	launcher, err := newLauncher(t.WS, cfg)
	if err != nil {
		return Slot{}, err
	}
	if err := launcher.checkAgentExecutable(cfg.claudeAlias(alias), next.Cwd); err != nil {
		return Slot{}, err
	}
	if err := cmdSave(t.WS, true); err != nil {
		return Slot{}, fmt.Errorf("no se pudo guardar la sesión de origen: %w", err)
	}
	spec := launcher.slotSpec("", false, &next, next.SessionID != "")
	if err := t.respawnPane(pane, spec); err != nil {
		_ = t.setSlotOptions(pane, windowSpec{slot: source, name: source.Alias, display: source.Status})
		return Slot{}, err
	}
	if err := cmdSave(t.WS, true); err != nil {
		return next, fmt.Errorf("se retomó la sesión pero no se pudo guardar el workspace: %w", err)
	}
	return next, nil
}
