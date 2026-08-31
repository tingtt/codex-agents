package tui

import (
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/tingtt/codex-agents/internal/session"
)

func (model *OverviewModel) render() string {
	width := max(model.width, 20)
	scope := "current folder"
	if model.scope == AllFolders {
		scope = "all folders"
	}
	lines := []string{truncateLine(fmt.Sprintf("codex-agents · %s", scope), width)}
	switch model.mode {
	case ModeSearch:
		lines = append(lines, truncateLine("Search: "+model.query+"_", width))
	case ModeRename:
		lines = append(lines, truncateLine("Rename: "+model.renameDraft+"_", width))
	case ModeCloseConfirm, ModeForceConfirm:
		return model.renderCloseConfirmation(width)
	default:
		lines = append(lines, "")
	}

	visible := model.visibleSessions()
	if len(visible) == 0 {
		lines = append(lines, "No sessions")
	} else {
		if width >= 72 {
			lines = append(lines, truncateLine("  AGENT         WRITER    SESSION                         UPDATED  ID", width))
		}
		lastCWD := ""
		for _, candidate := range visible {
			if model.scope == AllFolders && candidate.CWD != lastCWD {
				lines = append(lines, truncateLine("["+candidate.CWD+"]", width))
				lastCWD = candidate.CWD
			}
			lines = append(lines, model.renderSession(candidate, width))
		}
	}

	if model.feedback != "" {
		lines = append(lines, "", truncateLine("! "+model.feedback, width))
	}
	footer := "↑/↓ move  Enter open  Ctrl+A folders  Ctrl+R rename  Ctrl+X close  / search  R refresh  Esc quit"
	lines = append(lines, "", truncateLine(footer, width))
	if model.height > 0 && len(lines) > model.height {
		lines = lines[:model.height]
	}
	return strings.Join(lines, "\n")
}

func (model *OverviewModel) renderCloseConfirmation(width int) string {
	impact := model.closeImpact
	if impact == nil {
		return "Close confirmation is unavailable\n\nEsc cancel"
	}
	title := "Close writer confirmation"
	action := "Ctrl+X send SIGTERM"
	if model.mode == ModeForceConfirm {
		title = "FORCE close confirmation"
		action = "F send SIGKILL"
	}
	command := strings.Join(impact.Command, " ")
	lines := []string{
		truncateLine(title, width), "",
		truncateLine(fmt.Sprintf("Category: %s", impact.Category), width),
		truncateLine(fmt.Sprintf("PID: %d  Start time: %d  UID: %d", impact.PID, impact.StartTime, impact.UID), width),
		truncateLine("Command: "+command, width), "", "Affected sessions:",
	}
	working := false
	for _, threadID := range impact.ThreadIDs {
		label, state := threadID, session.AgentUnknown
		for _, candidate := range model.sessions {
			if candidate.ID == threadID {
				label, state = candidate.DisplayName(), candidate.Agent.State
				break
			}
		}
		if state == session.AgentWorking {
			working = true
		}
		lines = append(lines, truncateLine(fmt.Sprintf("- %s  [%s]  %s", label, state, threadID), width))
	}
	if working {
		lines = append(lines, "", truncateLine("WARNING: one or more affected sessions are Working.", width))
	}
	if model.mode == ModeForceConfirm {
		lines = append(lines, "", truncateLine("WARNING: SIGKILL does not allow graceful cleanup.", width))
	} else if model.forceAllowed {
		lines = append(lines, "", truncateLine("SIGTERM timed out. Press F to review force close.", width))
	}
	if model.feedback != "" {
		lines = append(lines, "", truncateLine("! "+model.feedback, width))
	}
	lines = append(lines, "", truncateLine(action+"  R revalidate  Esc cancel", width))
	if model.height > 0 && len(lines) > model.height {
		lines = lines[:model.height]
	}
	return strings.Join(lines, "\n")
}

func (model *OverviewModel) renderSession(candidate session.Session, width int) string {
	marker := " "
	if candidate.ID == model.focusID {
		marker = ">"
	}
	agent := agentLabel(candidate.Agent)
	writer := writerLabel(candidate.Writer.State)
	label := candidate.DisplayName()
	updated := relativeTime(model.now(), candidate.UpdatedAt)
	shortID := candidate.ID
	if len(shortID) > 8 {
		shortID = shortID[:8]
	}
	if width < 72 {
		return truncateLine(fmt.Sprintf("%s %s/%s %s · %s · %s", marker, agent, writer, label, updated, shortID), width)
	}
	label = ansi.TruncateWc(label, 31, "…")
	return truncateLine(fmt.Sprintf("%s %-13s %-9s %-31s %-8s %s", marker, agent, writer, label, updated, shortID), width)
}

func agentLabel(evidence session.AgentEvidence) string {
	label := map[session.AgentState]string{
		session.AgentWorking:    "Working",
		session.AgentNeedsInput: "Needs input",
		session.AgentIdle:       "Idle",
		session.AgentError:      "Error",
		session.AgentUnknown:    "Unknown",
	}[evidence.State]
	if label == "" {
		label = "Unknown"
	}
	switch evidence.Level {
	case session.EvidenceDerived:
		return "~" + label
	case session.EvidenceUnknown:
		return "?" + label
	default:
		return label
	}
}

func writerLabel(state session.WriterState) string {
	label := map[session.WriterState]string{
		session.WriterNone:    "None",
		session.WriterManaged: "Managed",
		session.WriterCLI:     "CLI",
		session.WriterShared:  "Shared",
		session.WriterUnknown: "Unknown",
	}[state]
	if label == "" {
		return "Unknown"
	}
	return label
}

func relativeTime(now, updated time.Time) string {
	if updated.IsZero() {
		return "unknown"
	}
	duration := now.Sub(updated)
	if duration < 0 {
		duration = 0
	}
	switch {
	case duration < time.Minute:
		return "now"
	case duration < time.Hour:
		return fmt.Sprintf("%dm", int(duration.Minutes()))
	case duration < 24*time.Hour:
		return fmt.Sprintf("%dh", int(duration.Hours()))
	default:
		return fmt.Sprintf("%dd", int(duration.Hours()/24))
	}
}

func truncateLine(line string, width int) string {
	return ansi.TruncateWc(line, max(width, 1), "…")
}
