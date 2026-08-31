package tui

import (
	"context"
	"errors"
	"time"

	tea "charm.land/bubbletea/v2"
	clientapi "github.com/tingtt/codex-agents/internal/client"
	"github.com/tingtt/codex-agents/internal/protocol"
	"github.com/tingtt/codex-agents/internal/session"
)

type SupervisorAPI interface {
	List(context.Context, string, bool) (protocol.CatalogSnapshotBody, error)
	Rename(context.Context, string, string) error
	StartAndAttach(context.Context, string, string, protocol.TerminalSize) (clientapi.AttachmentSnapshot, error)
	Attach(context.Context, protocol.ProcessID, protocol.TerminalSize) (clientapi.AttachmentSnapshot, error)
	Resize(context.Context, protocol.ProcessID, protocol.TerminalSize) error
	Detach(context.Context, protocol.ProcessID) error
	CloseWriter(context.Context, protocol.WriterImpactToken, bool) error
	Input(protocol.ProcessID, []byte) error
	Events() <-chan clientapi.Event
	Done() <-chan struct{}
}

type attachedFinishedMsg struct{ err error }
type overviewRefreshTickMsg time.Time

const overviewRefreshInterval = 5 * time.Second

// RootModel runs the overview in Bubble Tea and temporarily yields the real
// terminal to AttachedTerminal. Stateful terminal control sequences are never
// interpreted as ordinary Bubble Tea view content.
type RootModel struct {
	overview   *OverviewModel
	supervisor SupervisorAPI
	width      int
	height     int
}

func NewRootModel(overview *OverviewModel, supervisor SupervisorAPI) *RootModel {
	root := &RootModel{overview: overview, supervisor: supervisor, width: 80, height: 24}
	overview.actions.Open = root.openCommand
	overview.actions.Close = root.closeCommand
	return root
}

func (model *RootModel) Init() tea.Cmd {
	return tea.Batch(model.overview.Init(), scheduleOverviewRefresh())
}

func (model *RootModel) Update(message tea.Msg) (tea.Model, tea.Cmd) {
	switch message := message.(type) {
	case tea.WindowSizeMsg:
		model.width, model.height = message.Width, message.Height
	case attachedFinishedMsg:
		if message.err != nil {
			model.overview.feedback = "Terminal session ended: " + message.err.Error()
		} else {
			model.overview.feedback = "Detached"
		}
		return model, model.overview.refreshCommand()
	case overviewRefreshTickMsg:
		return model, tea.Batch(model.overview.refreshCommand(), scheduleOverviewRefresh())
	}
	_, command := model.overview.Update(message)
	return model, command
}

func scheduleOverviewRefresh() tea.Cmd {
	return tea.Tick(overviewRefreshInterval, func(now time.Time) tea.Msg { return overviewRefreshTickMsg(now) })
}

func (model *RootModel) View() tea.View { return model.overview.View() }

func (model *RootModel) openCommand(selected session.Session) tea.Cmd {
	terminal := NewAttachedTerminal(model.supervisor, selected, model.terminalSize())
	return tea.Exec(terminal, func(err error) tea.Msg { return attachedFinishedMsg{err: err} })
}

func (model *RootModel) closeCommand(impact protocol.WriterImpactToken, force bool) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 7*time.Second)
		defer cancel()
		err := model.supervisor.CloseWriter(ctx, impact, force)
		canForce := false
		var requestErr *clientapi.RequestError
		if errors.As(err, &requestErr) && requestErr.Code == "writerCloseTimeout" {
			canForce = true
		}
		return CloseResultMsg{Force: force, CanForce: canForce, Err: err}
	}
}

func (model *RootModel) terminalSize() protocol.TerminalSize {
	rows, columns := max(model.height, 1), max(model.width, 1)
	if rows > int(^uint16(0)) {
		rows = int(^uint16(0))
	}
	if columns > int(^uint16(0)) {
		columns = int(^uint16(0))
	}
	return protocol.TerminalSize{Rows: uint16(rows), Columns: uint16(columns)}
}

func sessionFromCatalog(candidate protocol.CatalogSession) session.Session {
	agentState := session.AgentState(candidate.AgentState)
	switch agentState {
	case session.AgentWorking, session.AgentNeedsInput, session.AgentIdle, session.AgentError:
	default:
		agentState = session.AgentUnknown
	}
	evidence := session.EvidenceLevel(candidate.EvidenceLevel)
	switch evidence {
	case session.EvidenceAuthoritative, session.EvidenceDerived:
	default:
		evidence = session.EvidenceUnknown
	}
	writerState := session.WriterState(candidate.WriterState)
	switch writerState {
	case session.WriterNone, session.WriterManaged, session.WriterCLI, session.WriterShared:
	default:
		writerState = session.WriterUnknown
	}
	var writerOwner *session.WriterOwnerEvidence
	if candidate.WriterOwner != nil {
		writerOwner = &session.WriterOwnerEvidence{
			Category: candidate.WriterOwner.Category, PID: candidate.WriterOwner.PID,
			StartTime: candidate.WriterOwner.StartTime, UID: candidate.WriterOwner.UID,
			Executable: candidate.WriterOwner.Executable,
			Command:    append([]string(nil), candidate.WriterOwner.Command...),
			ThreadIDs:  append([]string(nil), candidate.WriterOwner.ThreadIDs...),
		}
	}
	return session.Session{
		ID: candidate.ID, Name: candidate.Name, Preview: candidate.Preview, CWD: candidate.CWD,
		UpdatedAt:   time.Unix(candidate.UpdatedAt, 0),
		Agent:       session.AgentEvidence{State: agentState, Level: evidence, Source: "supervisor snapshot"},
		Writer:      session.WriterEvidence{State: writerState, Source: candidate.WriterReason},
		WriterOwner: writerOwner,
		ManagedID:   candidate.ManagedID, Attached: candidate.Attached,
	}
}

// SupervisorActions obtains overview snapshots through the daemon.
func SupervisorActions(supervisor SupervisorAPI) Actions {
	return Actions{Refresh: func(scope FolderScope, currentCWD string) tea.Cmd {
		return func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			snapshot, err := supervisor.List(ctx, currentCWD, scope == AllFolders)
			if err != nil {
				return CatalogErrorMsg{Err: err}
			}
			sessions := make([]session.Session, 0, len(snapshot.Sessions))
			for _, candidate := range snapshot.Sessions {
				sessions = append(sessions, sessionFromCatalog(candidate))
			}
			warnings := make([]error, 0, len(snapshot.Warnings))
			for _, warning := range snapshot.Warnings {
				warnings = append(warnings, errors.New(warning))
			}
			return CatalogSnapshotMsg{Sessions: sessions, Warnings: warnings}
		}
	}, Rename: func(threadID, name string) tea.Cmd {
		return func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			err := supervisor.Rename(ctx, threadID, name)
			return RenameResultMsg{ThreadID: threadID, Name: name, Err: err}
		}
	}}
}
