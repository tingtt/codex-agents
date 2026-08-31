package session

import "slices"

// StateFacts are independent observations used by the reducer.
type StateFacts struct {
	AppServerStatus string
	ActiveFlags     []string
	OwnerAppServer  bool
	Writer          WriterEvidence
	LatestTurn      *TurnEvidence
	LatestTurnFresh bool
}

// ReduceAgentState follows the fixed evidence priority without inferring writer
// ownership from app-server loaded state.
func ReduceAgentState(facts StateFacts) AgentEvidence {
	if facts.OwnerAppServer {
		switch facts.AppServerStatus {
		case "active":
			if slices.Contains(facts.ActiveFlags, "waitingOnApproval") || slices.Contains(facts.ActiveFlags, "waitingOnUserInput") {
				return AgentEvidence{State: AgentNeedsInput, Level: EvidenceAuthoritative, Source: "owner app-server active flag"}
			}
			return AgentEvidence{State: AgentWorking, Level: EvidenceAuthoritative, Source: "owner app-server status"}
		case "idle":
			return AgentEvidence{State: AgentIdle, Level: EvidenceAuthoritative, Source: "owner app-server status"}
		case "systemError":
			return AgentEvidence{State: AgentError, Level: EvidenceAuthoritative, Source: "owner app-server status"}
		}
	}

	activeWriter := facts.Writer.State == WriterManaged || facts.Writer.State == WriterCLI || facts.Writer.State == WriterShared
	if facts.LatestTurn != nil {
		switch facts.LatestTurn.Status {
		case "inProgress":
			if activeWriter && facts.LatestTurnFresh {
				return AgentEvidence{State: AgentWorking, Level: EvidenceDerived, Source: "active writer and fresh persisted turn"}
			}
		case "completed":
			if activeWriter || facts.Writer.State == WriterNone {
				return AgentEvidence{State: AgentIdle, Level: EvidenceDerived, Source: "persisted turn and writer evidence"}
			}
		case "failed":
			if activeWriter || facts.Writer.State == WriterNone {
				return AgentEvidence{State: AgentError, Level: EvidenceDerived, Source: "persisted turn and writer evidence"}
			}
		}
	}
	return AgentEvidence{State: AgentUnknown, Level: EvidenceUnknown, Source: "insufficient evidence"}
}
