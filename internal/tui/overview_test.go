package tui

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/tingtt/codex-agents/internal/protocol"
	"github.com/tingtt/codex-agents/internal/session"
)

type refreshRequestedMsg struct{ Scope FolderScope }
type renameRequestedMsg struct{ ID, Name string }

func TestOverviewFocusSurvivesRefreshAndDeletedRow(t *testing.T) {
	model := fixtureOverviewModel()
	update(model, CatalogSnapshotMsg{Sessions: fixtureSessions()})
	press(model, tea.Key{Code: tea.KeyDown})
	focused := model.focusID
	if focused == "" {
		t.Fatal("focus was not assigned")
	}
	reordered := fixtureSessions()
	reordered[0].UpdatedAt = reordered[0].UpdatedAt.Add(-24 * time.Hour)
	update(model, CatalogSnapshotMsg{Sessions: reordered})
	if model.focusID != focused {
		t.Fatalf("focus after refresh = %s, want %s", model.focusID, focused)
	}
	remaining := []session.Session{reordered[0]}
	update(model, CatalogSnapshotMsg{Sessions: remaining})
	if model.focusID != remaining[0].ID {
		t.Fatalf("focus after deletion = %s, want remaining row", model.focusID)
	}
}

func TestOverviewKeyTransitionsAndFakeCatalogJourney(t *testing.T) {
	model := fixtureOverviewModel()
	update(model, CatalogSnapshotMsg{Sessions: fixtureSessions()})
	command := press(model, tea.Key{Code: 'a', Mod: tea.ModCtrl})
	if model.scope != AllFolders || command == nil || command().(refreshRequestedMsg).Scope != AllFolders {
		t.Fatalf("Ctrl+A did not switch and refresh all folders")
	}

	press(model, tea.Key{Code: '/'})
	press(model, tea.Key{Code: 'o', Text: "other"})
	if model.mode != ModeSearch || len(model.visibleSessions()) != 1 || model.visibleSessions()[0].CWD != "/workspace/other" {
		t.Fatalf("search state = mode %d query %q visible %+v", model.mode, model.query, model.visibleSessions())
	}
	press(model, tea.Key{Code: tea.KeyEscape})
	if model.mode != ModeOverview || model.query != "" {
		t.Fatal("Esc did not cancel search")
	}

	command = press(model, tea.Key{Code: 'R', Text: "R"})
	if command == nil {
		t.Fatal("R did not request refresh")
	}
	if command = press(model, tea.Key{Code: tea.KeyEscape}); command == nil {
		t.Fatal("Esc did not request quit from overview")
	}
}

func TestInlineRenameCommitsOnlyAfterSuccessAndRollsBackOnError(t *testing.T) {
	model := fixtureOverviewModel()
	sessions := fixtureSessions()
	update(model, CatalogSnapshotMsg{Sessions: sessions})
	selected, _ := model.selected()
	press(model, tea.Key{Code: 'r', Mod: tea.ModCtrl})
	if model.mode != ModeRename || model.renameDraft != selected.Name {
		t.Fatalf("rename start = mode %d draft %q", model.mode, model.renameDraft)
	}
	for range len([]rune(model.renameDraft)) {
		press(model, tea.Key{Code: tea.KeyBackspace})
	}
	press(model, tea.Key{Code: 'n', Text: "new name"})
	command := press(model, tea.Key{Code: tea.KeyEnter})
	request := command().(renameRequestedMsg)
	if request.ID != selected.ID || request.Name != "new name" {
		t.Fatalf("rename request = %+v", request)
	}
	before, _ := model.selected()
	if before.Name != selected.Name {
		t.Fatal("optimistic rename changed displayed state")
	}
	update(model, RenameResultMsg{ThreadID: selected.ID, Name: "new name", Err: errors.New("fixture failure")})
	afterFailure, _ := model.selected()
	if afterFailure.Name != selected.Name || model.mode != ModeRename || !strings.Contains(model.feedback, "fixture failure") {
		t.Fatalf("rename failure did not roll back: session=%+v mode=%d feedback=%q", afterFailure, model.mode, model.feedback)
	}
	command = press(model, tea.Key{Code: tea.KeyEnter})
	_ = command()
	update(model, RenameResultMsg{ThreadID: selected.ID, Name: "new name"})
	afterSuccess, _ := model.selected()
	if afterSuccess.Name != "new name" || model.mode != ModeOverview {
		t.Fatalf("rename success = session=%+v mode=%d", afterSuccess, model.mode)
	}
}

func TestEmptyRenameAndDisabledActionsRemainSafe(t *testing.T) {
	model := fixtureOverviewModel()
	update(model, CatalogSnapshotMsg{Sessions: fixtureSessions()})
	model.capabilities.Open = false
	model.capabilities.Close = false
	press(model, tea.Key{Code: tea.KeyEnter})
	if model.feedback != model.capabilities.OpenReason {
		t.Fatalf("disabled open feedback = %q", model.feedback)
	}
	press(model, tea.Key{Code: 'x', Mod: tea.ModCtrl})
	if model.feedback != model.capabilities.CloseReason {
		t.Fatalf("disabled close feedback = %q", model.feedback)
	}
	update(model, CatalogErrorMsg{Err: errors.New("app-server unavailable")})
	if model.capabilities.Close || !strings.Contains(model.feedback, "app-server unavailable") {
		t.Fatalf("catalog error changed safety state: close=%v feedback=%q", model.capabilities.Close, model.feedback)
	}

	model.capabilities.Rename = true
	press(model, tea.Key{Code: 'r', Mod: tea.ModCtrl})
	model.renameDraft = ""
	if command := press(model, tea.Key{Code: tea.KeyEnter}); command != nil || model.feedback != "Name must not be empty" {
		t.Fatalf("empty rename command=%v feedback=%q", command, model.feedback)
	}
	press(model, tea.Key{Code: tea.KeyEscape})
	if model.mode != ModeOverview {
		t.Fatal("Esc did not roll back rename")
	}
}

func TestSupervisorMessagesUpdateIndependentWriterEvidence(t *testing.T) {
	model := fixtureOverviewModel()
	update(model, CatalogSnapshotMsg{Sessions: fixtureSessions()})
	selected, _ := model.selected()
	update(model, SupervisorEventMsg{Fact: RuntimeFact{
		ThreadID: selected.ID,
		Writer:   session.WriterEvidence{State: session.WriterManaged, Source: "supervisor"},
	}})
	updated, _ := model.selected()
	if updated.Writer.State != session.WriterManaged || updated.Agent.State != session.AgentUnknown {
		t.Fatalf("runtime event conflated state axes: agent=%s writer=%s", updated.Agent.State, updated.Writer.State)
	}
}

func TestNextSupervisorEventCreatesBubbleTeaMessage(t *testing.T) {
	events := make(chan RuntimeFact, 1)
	events <- RuntimeFact{ThreadID: "fixture", Writer: session.WriterEvidence{State: session.WriterManaged}}
	close(events)
	message, ok := NextSupervisorEvent(events)().(SupervisorEventMsg)
	if !ok || message.Fact.ThreadID != "fixture" {
		t.Fatalf("supervisor message = %#v", message)
	}
	if message := NextSupervisorEvent(events)(); message != nil {
		t.Fatalf("closed supervisor stream returned %#v", message)
	}
}

func TestOverviewGoldenWideAndNarrow(t *testing.T) {
	for _, test := range []struct {
		name   string
		width  int
		golden string
	}{
		{name: "wide", width: 100, golden: "testdata/overview-wide.golden"},
		{name: "narrow", width: 42, golden: "testdata/overview-narrow.golden"},
	} {
		t.Run(test.name, func(t *testing.T) {
			model := fixtureOverviewModel()
			model.scope = AllFolders
			model.width = test.width
			update(model, CatalogSnapshotMsg{Sessions: fixtureSessions()})
			got := model.View().Content
			want, err := os.ReadFile(test.golden)
			if err != nil {
				t.Fatal(err)
			}
			if got != strings.TrimSuffix(string(want), "\n") {
				t.Fatalf("view mismatch\n--- got ---\n%s\n--- want ---\n%s", got, want)
			}
		})
	}
}

func fixtureOverviewModel() *OverviewModel {
	model := NewOverviewModel("/workspace/current", Capabilities{
		Open: true, Rename: true, Close: false,
	}, Actions{
		Refresh: func(scope FolderScope, _ string) tea.Cmd {
			return func() tea.Msg { return refreshRequestedMsg{Scope: scope} }
		},
		Rename: func(id, name string) tea.Cmd {
			return func() tea.Msg { return renameRequestedMsg{ID: id, Name: name} }
		},
	})
	model.now = func() time.Time { return time.Unix(10_000, 0) }
	return model
}

func TestCloseRequiresTwoStageConfirmationAndSeparateForceConfirmation(t *testing.T) {
	const first = "123e4567-e89b-12d3-a456-426614174000"
	const second = "223e4567-e89b-12d3-a456-426614174000"
	var requested []struct{ force bool }
	model := NewOverviewModel("/workspace/current", Capabilities{Close: true}, Actions{
		Close: func(_ protocol.WriterImpactToken, force bool) tea.Cmd {
			requested = append(requested, struct{ force bool }{force})
			return nil
		},
	})
	model.sessions = []session.Session{
		{ID: first, Name: "parent", CWD: "/workspace/current", Agent: session.AgentEvidence{State: session.AgentWorking},
			Writer: session.WriterEvidence{State: session.WriterCLI}, WriterOwner: &session.WriterOwnerEvidence{
				PID: 42, StartTime: 99, UID: 501, Executable: "/opt/codex", Command: []string{"codex", "resume"}, ThreadIDs: []string{second, first},
			}},
		{ID: second, Name: "fork", CWD: "/workspace/current", Agent: session.AgentEvidence{State: session.AgentIdle},
			Writer: session.WriterEvidence{State: session.WriterCLI}},
	}
	model.reconcileFocus(0)
	press(model, tea.Key{Code: 'x', Mod: tea.ModCtrl})
	if model.mode != ModeCloseConfirm || len(requested) != 0 {
		t.Fatalf("first Ctrl+X mode=%v requests=%d", model.mode, len(requested))
	}
	view := model.render()
	for _, want := range []string{"PID: 42", "codex resume", first, second, "Working"} {
		if !strings.Contains(view, want) {
			t.Fatalf("confirmation missing %q:\n%s", want, view)
		}
	}
	press(model, tea.Key{Code: 'x', Mod: tea.ModCtrl})
	if len(requested) != 1 || requested[0].force {
		t.Fatalf("SIGTERM requests=%v", requested)
	}
	update(model, CloseResultMsg{Err: errors.New("timeout"), CanForce: true})
	press(model, tea.Key{Code: 'F', Text: "F"})
	if model.mode != ModeForceConfirm || len(requested) != 1 {
		t.Fatalf("force review mode=%v requests=%v", model.mode, requested)
	}
	press(model, tea.Key{Code: 'F', Text: "F"})
	if len(requested) != 2 || !requested[1].force {
		t.Fatalf("SIGKILL requests=%v", requested)
	}
}

func TestCloseRejectsSharedAndUnknownOwners(t *testing.T) {
	for _, state := range []session.WriterState{session.WriterShared, session.WriterUnknown} {
		model := NewOverviewModel("/workspace/current", Capabilities{Close: true}, Actions{})
		model.sessions = []session.Session{{
			ID: "123e4567-e89b-12d3-a456-426614174000", CWD: "/workspace/current",
			Writer:      session.WriterEvidence{State: state, Source: "fixture"},
			WriterOwner: &session.WriterOwnerEvidence{PID: 42},
		}}
		model.reconcileFocus(0)
		press(model, tea.Key{Code: 'x', Mod: tea.ModCtrl})
		if model.mode != ModeOverview || model.feedback == "" {
			t.Fatalf("state=%s mode=%v feedback=%q", state, model.mode, model.feedback)
		}
	}
}

func fixtureSessions() []session.Session {
	return []session.Session{
		{
			ID: "123e4567-e89b-12d3-a456-426614174000", Name: "duplicate", CWD: "/workspace/current", UpdatedAt: time.Unix(9_880, 0),
			Agent: session.AgentEvidence{State: session.AgentNeedsInput, Level: session.EvidenceAuthoritative}, Writer: session.WriterEvidence{State: session.WriterCLI},
		},
		{
			ID: "223e4567-e89b-12d3-a456-426614174000", Name: "duplicate", CWD: "/workspace/current", UpdatedAt: time.Unix(6_400, 0),
			Agent: session.AgentEvidence{State: session.AgentUnknown, Level: session.EvidenceUnknown}, Writer: session.WriterEvidence{State: session.WriterUnknown},
		},
		{
			ID: "323e4567-e89b-12d3-a456-426614174000", CWD: "/workspace/current", UpdatedAt: time.Unix(10_000-2*86_400, 0),
			Agent: session.AgentEvidence{State: session.AgentIdle, Level: session.EvidenceDerived}, Writer: session.WriterEvidence{State: session.WriterNone},
		},
		{
			ID: "423e4567-e89b-12d3-a456-426614174000", Preview: "other preview", CWD: "/workspace/other", UpdatedAt: time.Unix(9_970, 0),
			Agent: session.AgentEvidence{State: session.AgentWorking, Level: session.EvidenceDerived}, Writer: session.WriterEvidence{State: session.WriterManaged},
		},
	}
}

func update(model *OverviewModel, message tea.Msg) tea.Cmd {
	_, command := model.Update(message)
	return command
}

func press(model *OverviewModel, key tea.Key) tea.Cmd {
	return update(model, tea.KeyPressMsg(key))
}
