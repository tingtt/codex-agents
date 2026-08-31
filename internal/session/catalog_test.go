package session

import (
	"context"
	"errors"
	"testing"

	"github.com/tingtt/codex-agents/internal/appserver"
)

const sessionThreadID = "123e4567-e89b-12d3-a456-426614174000"

type catalogFixture struct {
	threads    []appserver.Thread
	latest     *appserver.Turn
	latestErr  error
	renameErr  error
	renameName string
}

type writerProbeFixture struct {
	observations map[string]WriterObservation
	calls        int
	threadIDs    []string
}

func (fixture *writerProbeFixture) ObserveWriters(threadIDs []string) map[string]WriterObservation {
	fixture.calls++
	fixture.threadIDs = append([]string(nil), threadIDs...)
	return fixture.observations
}

func (fixture *catalogFixture) ListAllThreads(context.Context, *string) ([]appserver.Thread, error) {
	return fixture.threads, nil
}

func (fixture *catalogFixture) LatestTurn(context.Context, string) (*appserver.Turn, error) {
	return fixture.latest, fixture.latestErr
}

func (fixture *catalogFixture) SetThreadName(_ context.Context, _ string, name string) error {
	fixture.renameName = name
	return fixture.renameErr
}

func TestCatalogDoesNotTreatIsolatedNotLoadedAsIdleOrWriterEvidence(t *testing.T) {
	preview := "preview"
	fixture := &catalogFixture{threads: []appserver.Thread{{
		ID: sessionThreadID, Preview: &preview, CWD: "/workspace",
		CreatedAt: 1, UpdatedAt: 2, Status: appserver.ThreadStatus{Type: "notLoaded"},
	}}}
	catalog := &Catalog{API: fixture, OwnerStatusAuthoritative: false}
	snapshot, err := catalog.Load(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Sessions) != 1 {
		t.Fatalf("sessions = %+v", snapshot.Sessions)
	}
	session := snapshot.Sessions[0]
	if session.Agent.State != AgentUnknown || session.Writer.State != WriterUnknown {
		t.Fatalf("notLoaded reduced to agent=%s writer=%s", session.Agent.State, session.Writer.State)
	}
}

func TestCatalogKeepsRowsWhenLatestTurnIsUnavailable(t *testing.T) {
	fixture := &catalogFixture{
		threads:   []appserver.Thread{{ID: sessionThreadID, CWD: "/workspace", CreatedAt: 1, UpdatedAt: 2}},
		latestErr: errors.New("unsupported history"),
	}
	snapshot, err := (&Catalog{API: fixture}).Load(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Sessions) != 1 || len(snapshot.Warnings) != 1 || snapshot.Sessions[0].Agent.State != AgentUnknown {
		t.Fatalf("snapshot = %+v", snapshot)
	}
}

func TestReducerUsesFixedEvidencePriority(t *testing.T) {
	tests := []struct {
		name  string
		facts StateFacts
		want  AgentEvidence
	}{
		{
			name:  "owner app-server needs input",
			facts: StateFacts{OwnerAppServer: true, AppServerStatus: "active", ActiveFlags: []string{"waitingOnApproval"}, Writer: WriterEvidence{State: WriterShared}},
			want:  AgentEvidence{State: AgentNeedsInput, Level: EvidenceAuthoritative},
		},
		{
			name:  "fresh active persisted turn",
			facts: StateFacts{Writer: WriterEvidence{State: WriterCLI}, LatestTurn: &TurnEvidence{Status: "inProgress"}, LatestTurnFresh: true},
			want:  AgentEvidence{State: AgentWorking, Level: EvidenceDerived},
		},
		{
			name:  "stale in-progress turn",
			facts: StateFacts{Writer: WriterEvidence{State: WriterCLI}, LatestTurn: &TurnEvidence{Status: "inProgress"}, LatestTurnFresh: false},
			want:  AgentEvidence{State: AgentUnknown, Level: EvidenceUnknown},
		},
		{
			name:  "unknown future status",
			facts: StateFacts{OwnerAppServer: true, AppServerStatus: "future", Writer: WriterEvidence{State: WriterUnknown}},
			want:  AgentEvidence{State: AgentUnknown, Level: EvidenceUnknown},
		},
		{
			name: "non-owner waiting flag is not authoritative",
			facts: StateFacts{
				OwnerAppServer: false, AppServerStatus: "active", ActiveFlags: []string{"waitingOnUserInput"},
				Writer: WriterEvidence{State: WriterShared},
			},
			want: AgentEvidence{State: AgentUnknown, Level: EvidenceUnknown},
		},
		{
			name:  "completed turn without writer evidence remains unknown",
			facts: StateFacts{Writer: WriterEvidence{State: WriterUnknown}, LatestTurn: &TurnEvidence{Status: "completed"}},
			want:  AgentEvidence{State: AgentUnknown, Level: EvidenceUnknown},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := ReduceAgentState(test.facts)
			if got.State != test.want.State || got.Level != test.want.Level {
				t.Fatalf("ReduceAgentState() = %+v, want state=%s level=%s", got, test.want.State, test.want.Level)
			}
		})
	}
}

func TestCatalogBatchesWriterObservationAndRequiresRecencyAdvanceForWorking(t *testing.T) {
	started := int64(1)
	fixture := &catalogFixture{
		threads: []appserver.Thread{{ID: sessionThreadID, CWD: "/workspace", CreatedAt: 1, UpdatedAt: 2}},
		latest:  &appserver.Turn{ID: "turn", Status: "inProgress", StartedAt: &started},
	}
	writers := &writerProbeFixture{observations: map[string]WriterObservation{
		sessionThreadID: {Writer: WriterEvidence{State: WriterCLI, Source: "fixture active lock"}},
	}}
	catalog := &Catalog{API: fixture, WriterProbe: writers}
	first, err := catalog.Load(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if first.Sessions[0].Agent.State != AgentUnknown {
		t.Fatalf("first unchanged in-progress state = %s, want unknown", first.Sessions[0].Agent.State)
	}
	fixture.threads[0].UpdatedAt = 3
	second, err := catalog.Load(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if second.Sessions[0].Agent.State != AgentWorking || second.Sessions[0].Agent.Level != EvidenceDerived {
		t.Fatalf("advanced active turn evidence = %+v", second.Sessions[0].Agent)
	}
	if writers.calls != 2 || len(writers.threadIDs) != 1 || writers.threadIDs[0] != sessionThreadID {
		t.Fatalf("writer batch calls=%d ids=%v", writers.calls, writers.threadIDs)
	}
}

func TestCatalogRenameDoesNotClaimSuccessOnError(t *testing.T) {
	fixture := &catalogFixture{renameErr: errors.New("rename failed")}
	catalog := &Catalog{API: fixture}
	if err := catalog.Rename(context.Background(), sessionThreadID, "new name"); err == nil {
		t.Fatal("Rename() succeeded")
	}
	if fixture.renameName != "new name" {
		t.Fatalf("rename request name = %q", fixture.renameName)
	}
}

func FuzzReduceAgentStateAlwaysReturnsClosedEnums(f *testing.F) {
	f.Add("active", "waitingOnApproval", "cli", "inProgress", true, true)
	f.Add("future", "futureFlag", "unknown", "futureTurn", false, false)
	f.Fuzz(func(t *testing.T, status, flag, writerState, turnStatus string, owner, fresh bool) {
		facts := StateFacts{
			AppServerStatus: status, ActiveFlags: []string{flag}, OwnerAppServer: owner,
			Writer: WriterEvidence{State: WriterState(writerState)}, LatestTurnFresh: fresh,
		}
		if turnStatus != "" {
			facts.LatestTurn = &TurnEvidence{Status: turnStatus}
		}
		got := ReduceAgentState(facts)
		switch got.State {
		case AgentWorking, AgentNeedsInput, AgentIdle, AgentError, AgentUnknown:
		default:
			t.Fatalf("reducer returned open state %q", got.State)
		}
		switch got.Level {
		case EvidenceAuthoritative, EvidenceDerived, EvidenceUnknown:
		default:
			t.Fatalf("reducer returned open evidence level %q", got.Level)
		}
		if got.Level == EvidenceAuthoritative && !owner {
			t.Fatalf("non-owner evidence became authoritative: %+v", got)
		}
	})
}
