package tui

import (
	"errors"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/tingtt/codex-agents/internal/protocol"
	"github.com/tingtt/codex-agents/internal/session"
)

type FolderScope uint8

const (
	CurrentFolder FolderScope = iota
	AllFolders
)

type OverviewMode uint8

const (
	ModeOverview OverviewMode = iota
	ModeSearch
	ModeRename
	ModeCloseConfirm
	ModeForceConfirm
)

type Capabilities struct {
	Open         bool
	OpenReason   string
	Rename       bool
	RenameReason string
	Close        bool
	CloseReason  string
}

type Actions struct {
	Refresh func(FolderScope, string) tea.Cmd
	Rename  func(string, string) tea.Cmd
	Open    func(session.Session) tea.Cmd
	Close   func(protocol.WriterImpactToken, bool) tea.Cmd
}

type CatalogSnapshotMsg struct {
	Sessions []session.Session
	Warnings []error
}

type CatalogErrorMsg struct{ Err error }

type RenameResultMsg struct {
	ThreadID string
	Name     string
	Err      error
}

type CloseResultMsg struct {
	Force    bool
	CanForce bool
	Err      error
}

// RuntimeFact is supervisor evidence translated before it reaches Bubble Tea.
type RuntimeFact struct {
	ThreadID        string
	Writer          session.WriterEvidence
	OwnerAppServer  bool
	LatestTurnFresh bool
}

type SupervisorSnapshotMsg struct{ Facts []RuntimeFact }
type SupervisorEventMsg struct{ Fact RuntimeFact }

// OverviewModel contains no filesystem, process, or network access; effects are commands.
type OverviewModel struct {
	sessions     []session.Session
	currentCWD   string
	scope        FolderScope
	mode         OverviewMode
	query        string
	renameDraft  string
	pendingID    string
	closeImpact  *protocol.WriterImpactToken
	forceAllowed bool
	closePending bool
	focusID      string
	focusIndex   int
	width        int
	height       int
	feedback     string
	capabilities Capabilities
	actions      Actions
	now          func() time.Time
}

func NewOverviewModel(currentCWD string, capabilities Capabilities, actions Actions) *OverviewModel {
	if capabilities.OpenReason == "" {
		capabilities.OpenReason = "runtime ownership is not verified"
	}
	if capabilities.RenameReason == "" {
		capabilities.RenameReason = "thread/name/set is unavailable"
	}
	if capabilities.CloseReason == "" {
		capabilities.CloseReason = "close is disabled until the M8 safety gate"
	}
	return &OverviewModel{
		currentCWD:   currentCWD,
		width:        100,
		height:       24,
		capabilities: capabilities,
		actions:      actions,
		now:          time.Now,
	}
}

func (model *OverviewModel) Init() tea.Cmd {
	return model.refreshCommand()
}

func (model *OverviewModel) Update(message tea.Msg) (tea.Model, tea.Cmd) {
	switch message := message.(type) {
	case tea.WindowSizeMsg:
		model.width, model.height = message.Width, message.Height
	case CatalogSnapshotMsg:
		model.replaceSessions(message.Sessions)
		model.feedback = ""
		if warning := errors.Join(message.Warnings...); warning != nil {
			model.feedback = "Partial refresh: " + warning.Error()
		}
	case CatalogErrorMsg:
		if message.Err != nil {
			model.feedback = "Refresh failed: " + message.Err.Error()
		}
	case RenameResultMsg:
		return model, model.applyRenameResult(message)
	case CloseResultMsg:
		return model, model.applyCloseResult(message)
	case SupervisorSnapshotMsg:
		for _, fact := range message.Facts {
			model.applyRuntimeFact(fact)
		}
		model.reconcileFocus(model.focusIndex)
	case SupervisorEventMsg:
		model.applyRuntimeFact(message.Fact)
		model.reconcileFocus(model.focusIndex)
	case tea.KeyPressMsg:
		return model, model.updateKey(message)
	}
	return model, nil
}

func (model *OverviewModel) View() tea.View {
	return tea.NewView(model.render())
}

func (model *OverviewModel) updateKey(key tea.KeyPressMsg) tea.Cmd {
	switch model.mode {
	case ModeSearch:
		return model.updateSearchKey(key)
	case ModeRename:
		return model.updateRenameKey(key)
	case ModeCloseConfirm, ModeForceConfirm:
		return model.updateCloseKey(key)
	default:
		return model.updateOverviewKey(key)
	}
}

func (model *OverviewModel) updateOverviewKey(key tea.KeyPressMsg) tea.Cmd {
	switch key.String() {
	case "up", "k":
		model.moveFocus(-1)
	case "down", "j":
		model.moveFocus(1)
	case "ctrl+a":
		if model.scope == CurrentFolder {
			model.scope = AllFolders
		} else {
			model.scope = CurrentFolder
		}
		model.reconcileFocus(model.focusIndex)
		return model.refreshCommand()
	case "ctrl+r":
		selected, ok := model.selected()
		if !ok {
			model.feedback = "No session selected"
		} else if !model.capabilities.Rename {
			model.feedback = model.capabilities.RenameReason
		} else {
			model.mode = ModeRename
			model.renameDraft = selected.Name
			model.feedback = ""
		}
	case "/":
		model.mode = ModeSearch
		model.query = ""
		model.reconcileFocus(0)
	case "R":
		return model.refreshCommand()
	case "enter":
		selected, ok := model.selected()
		if !ok {
			model.feedback = "No session selected"
		} else if !model.capabilities.Open {
			model.feedback = model.capabilities.OpenReason
		} else if reason := sessionOpenDisabledReason(selected); reason != "" {
			model.feedback = reason
		} else if model.actions.Open != nil {
			return model.actions.Open(selected)
		}
	case "ctrl+x":
		if !model.capabilities.Close {
			model.feedback = model.capabilities.CloseReason
			return nil
		}
		selected, ok := model.selected()
		if !ok {
			model.feedback = "No session selected"
		} else if reason := sessionCloseDisabledReason(selected); reason != "" {
			model.feedback = reason
		} else {
			impact := impactToken(selected)
			model.closeImpact = &impact
			model.forceAllowed = false
			model.mode = ModeCloseConfirm
			model.feedback = ""
		}
	case "esc":
		return tea.Quit
	}
	return nil
}

func sessionCloseDisabledReason(selected session.Session) string {
	if selected.WriterOwner == nil {
		return writerDisabledReason("writer impact evidence is unavailable", selected.Writer.Source)
	}
	switch selected.Writer.State {
	case session.WriterManaged:
		if selected.ManagedID == nil {
			return "managed process identity is unavailable"
		}
		return ""
	case session.WriterCLI:
		return ""
	case session.WriterShared:
		return writerDisabledReason("shared app-server writers cannot be closed", selected.Writer.Source)
	default:
		return writerDisabledReason("writer ownership is not safely closeable", selected.Writer.Source)
	}
}

func impactToken(selected session.Session) protocol.WriterImpactToken {
	owner := selected.WriterOwner
	threadIDs := append([]string(nil), owner.ThreadIDs...)
	slices.Sort(threadIDs)
	category := session.WriterCategoryDirectCLI
	if selected.Writer.State == session.WriterManaged {
		category = session.WriterCategoryManagedCLI
	}
	return protocol.WriterImpactToken{
		Category: category, PID: owner.PID, StartTime: owner.StartTime, UID: owner.UID,
		Executable: owner.Executable, Command: append([]string(nil), owner.Command...),
		ThreadIDs: threadIDs, ManagedID: selected.ManagedID,
	}
}

func (model *OverviewModel) updateCloseKey(key tea.KeyPressMsg) tea.Cmd {
	if model.closePending {
		model.feedback = "Close request is already pending"
		return nil
	}
	switch key.String() {
	case "esc":
		model.clearCloseConfirmation()
	case "ctrl+x":
		if model.mode == ModeCloseConfirm && model.closeImpact != nil && model.actions.Close != nil {
			model.closePending = true
			return model.actions.Close(*model.closeImpact, false)
		}
	case "F":
		if model.mode == ModeCloseConfirm && model.forceAllowed {
			model.mode = ModeForceConfirm
			model.feedback = ""
		} else if model.mode == ModeForceConfirm && model.closeImpact != nil && model.actions.Close != nil {
			model.closePending = true
			return model.actions.Close(*model.closeImpact, true)
		}
	case "R":
		model.clearCloseConfirmation()
		return model.refreshCommand()
	}
	return nil
}

func (model *OverviewModel) applyCloseResult(message CloseResultMsg) tea.Cmd {
	if model.closeImpact == nil {
		return nil
	}
	model.closePending = false
	if message.Err != nil {
		model.mode = ModeCloseConfirm
		model.forceAllowed = !message.Force && message.CanForce
		model.feedback = "Close failed: " + message.Err.Error()
		return nil
	}
	forced := message.Force
	model.clearCloseConfirmation()
	if forced {
		model.feedback = "Writer force-closed"
	} else {
		model.feedback = "Writer closed"
	}
	return model.refreshCommand()
}

func (model *OverviewModel) clearCloseConfirmation() {
	model.mode = ModeOverview
	model.closeImpact = nil
	model.forceAllowed = false
	model.closePending = false
}

func sessionOpenDisabledReason(selected session.Session) string {
	switch selected.Writer.State {
	case session.WriterNone:
		return ""
	case session.WriterManaged:
		if selected.ManagedID == nil {
			return "managed process identity is unavailable"
		}
		if selected.Attached {
			return "another client is already attached"
		}
		return ""
	case session.WriterCLI:
		return writerDisabledReason("external CLI writer must be reviewed before resume", selected.Writer.Source)
	case session.WriterShared:
		return writerDisabledReason("shared app-server writers cannot be attached", selected.Writer.Source)
	default:
		return writerDisabledReason("writer ownership is unknown", selected.Writer.Source)
	}
}

func writerDisabledReason(reason, source string) string {
	if strings.TrimSpace(source) == "" {
		return reason
	}
	return reason + ": " + source
}

func (model *OverviewModel) updateSearchKey(key tea.KeyPressMsg) tea.Cmd {
	switch key.String() {
	case "esc":
		model.mode = ModeOverview
		model.query = ""
		model.reconcileFocus(0)
	case "enter":
		model.mode = ModeOverview
	case "backspace":
		model.query = removeLastRune(model.query)
		model.reconcileFocus(0)
	default:
		if text := key.Key().Text; text != "" {
			model.query += text
			model.reconcileFocus(0)
		}
	}
	return nil
}

func (model *OverviewModel) updateRenameKey(key tea.KeyPressMsg) tea.Cmd {
	switch key.String() {
	case "esc":
		model.mode = ModeOverview
		model.renameDraft = ""
		model.pendingID = ""
	case "enter":
		selected, ok := model.selected()
		if !ok {
			model.feedback = "No session selected"
			return nil
		}
		if strings.TrimSpace(model.renameDraft) == "" {
			model.feedback = "Name must not be empty"
			return nil
		}
		if model.actions.Rename == nil {
			model.feedback = model.capabilities.RenameReason
			return nil
		}
		model.pendingID = selected.ID
		return model.actions.Rename(selected.ID, model.renameDraft)
	case "backspace":
		model.renameDraft = removeLastRune(model.renameDraft)
	default:
		if text := key.Key().Text; text != "" {
			model.renameDraft += text
		}
	}
	return nil
}

func (model *OverviewModel) applyRenameResult(message RenameResultMsg) tea.Cmd {
	if model.pendingID == "" || message.ThreadID != model.pendingID {
		return nil
	}
	if message.Err != nil {
		model.feedback = "Rename failed: " + message.Err.Error()
		model.pendingID = ""
		return nil
	}
	for index := range model.sessions {
		if model.sessions[index].ID == message.ThreadID {
			model.sessions[index].Name = message.Name
			break
		}
	}
	model.mode = ModeOverview
	model.renameDraft = ""
	model.pendingID = ""
	model.feedback = "Renamed"
	model.reconcileFocus(model.focusIndex)
	return nil
}

func (model *OverviewModel) replaceSessions(sessions []session.Session) {
	oldIndex := model.focusIndex
	model.sessions = slices.Clone(sessions)
	model.reconcileFocus(oldIndex)
}

func (model *OverviewModel) applyRuntimeFact(fact RuntimeFact) {
	for index := range model.sessions {
		if model.sessions[index].ID != fact.ThreadID {
			continue
		}
		model.sessions[index].Writer = fact.Writer
		model.sessions[index].Agent = session.ReduceAgentState(session.StateFacts{
			AppServerStatus: model.sessions[index].AppServerStatus,
			ActiveFlags:     model.sessions[index].ActiveFlags,
			OwnerAppServer:  fact.OwnerAppServer,
			Writer:          fact.Writer,
			LatestTurn:      model.sessions[index].LatestTurn,
			LatestTurnFresh: fact.LatestTurnFresh,
		})
		return
	}
}

func (model *OverviewModel) visibleSessions() []session.Session {
	visible := make([]session.Session, 0, len(model.sessions))
	query := strings.ToLower(strings.TrimSpace(model.query))
	for _, candidate := range model.sessions {
		if model.scope == CurrentFolder && candidate.CWD != model.currentCWD {
			continue
		}
		if query != "" {
			haystack := strings.ToLower(strings.Join([]string{candidate.Name, candidate.Preview, candidate.ID, candidate.CWD}, "\n"))
			if !strings.Contains(haystack, query) {
				continue
			}
		}
		visible = append(visible, candidate)
	}
	slices.SortStableFunc(visible, compareSessions)
	return visible
}

func compareSessions(left, right session.Session) int {
	if left.CWD != right.CWD {
		return strings.Compare(left.CWD, right.CWD)
	}
	if priority := agentPriority(left.Agent.State) - agentPriority(right.Agent.State); priority != 0 {
		return priority
	}
	if left.UpdatedAt.After(right.UpdatedAt) {
		return -1
	}
	if left.UpdatedAt.Before(right.UpdatedAt) {
		return 1
	}
	return strings.Compare(left.ID, right.ID)
}

func agentPriority(state session.AgentState) int {
	switch state {
	case session.AgentNeedsInput:
		return 0
	case session.AgentWorking:
		return 1
	case session.AgentError:
		return 2
	case session.AgentIdle:
		return 3
	default:
		return 4
	}
}

func (model *OverviewModel) reconcileFocus(fallbackIndex int) {
	visible := model.visibleSessions()
	if len(visible) == 0 {
		model.focusID, model.focusIndex = "", 0
		return
	}
	for index, candidate := range visible {
		if candidate.ID == model.focusID {
			model.focusIndex = index
			return
		}
	}
	model.focusIndex = min(max(fallbackIndex, 0), len(visible)-1)
	model.focusID = visible[model.focusIndex].ID
}

func (model *OverviewModel) moveFocus(offset int) {
	visible := model.visibleSessions()
	if len(visible) == 0 {
		return
	}
	model.focusIndex = min(max(model.focusIndex+offset, 0), len(visible)-1)
	model.focusID = visible[model.focusIndex].ID
}

func (model *OverviewModel) selected() (session.Session, bool) {
	for _, candidate := range model.visibleSessions() {
		if candidate.ID == model.focusID {
			return candidate, true
		}
	}
	return session.Session{}, false
}

func (model *OverviewModel) refreshCommand() tea.Cmd {
	if model.actions.Refresh == nil {
		return nil
	}
	return model.actions.Refresh(model.scope, model.currentCWD)
}

func removeLastRune(value string) string {
	runes := []rune(value)
	if len(runes) == 0 {
		return value
	}
	return string(runes[:len(runes)-1])
}
