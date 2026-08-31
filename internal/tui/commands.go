package tui

import (
	"context"

	tea "charm.land/bubbletea/v2"
	"github.com/tingtt/codex-agents/internal/session"
)

// CatalogActions adapts catalog effects into Bubble Tea messages.
func CatalogActions(catalog *session.Catalog) Actions {
	return Actions{
		Refresh: func(scope FolderScope, currentCWD string) tea.Cmd {
			return func() tea.Msg {
				var cwd *string
				if scope == CurrentFolder {
					cwd = &currentCWD
				}
				snapshot, err := catalog.Load(context.Background(), cwd)
				if err != nil {
					return CatalogErrorMsg{Err: err}
				}
				return CatalogSnapshotMsg{Sessions: snapshot.Sessions, Warnings: snapshot.Warnings}
			}
		},
		Rename: func(threadID, name string) tea.Cmd {
			return func() tea.Msg {
				err := catalog.Rename(context.Background(), threadID, name)
				return RenameResultMsg{ThreadID: threadID, Name: name, Err: err}
			}
		},
	}
}

// NextSupervisorEvent converts one already-normalized supervisor fact into a
// Bubble Tea message. Calling it again subscribes to the next event.
func NextSupervisorEvent(events <-chan RuntimeFact) tea.Cmd {
	return func() tea.Msg {
		fact, open := <-events
		if !open {
			return nil
		}
		return SupervisorEventMsg{Fact: fact}
	}
}
