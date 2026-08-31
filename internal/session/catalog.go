package session

import (
	"context"
	"fmt"
	"sync"

	"github.com/tingtt/codex-agents/internal/appserver"
)

// CatalogAPI is implemented by appserver.Service for both proxy and isolated modes.
type CatalogAPI interface {
	ListAllThreads(context.Context, *string) ([]appserver.Thread, error)
	LatestTurn(context.Context, string) (*appserver.Turn, error)
	SetThreadName(context.Context, string, string) error
}

// WriterProbe provides independent runtime evidence for safe open decisions.
type WriterProbe interface {
	ObserveWriters([]string) map[string]WriterObservation
}

type Catalog struct {
	API                      CatalogAPI
	WriterProbe              WriterProbe
	OwnerStatusAuthoritative bool
	mu                       sync.Mutex
	lastUpdated              map[string]int64
}

type CatalogSnapshot struct {
	Sessions []Session
	Warnings []error
}

// ObserveWriters performs an immediate runtime-only observation. It is used
// for destructive-action revalidation and never falls back to catalog state.
func (catalog *Catalog) ObserveWriters(threadIDs []string) map[string]WriterObservation {
	if catalog == nil || catalog.WriterProbe == nil {
		return nil
	}
	return catalog.WriterProbe.ObserveWriters(threadIDs)
}

// Load obtains a fresh authoritative list and enriches each row with persisted
// latest-turn evidence when available. A turn-read failure does not hide rows.
func (catalog *Catalog) Load(ctx context.Context, cwd *string) (CatalogSnapshot, error) {
	threads, err := catalog.API.ListAllThreads(ctx, cwd)
	if err != nil {
		return CatalogSnapshot{}, err
	}
	threadIDs := make([]string, 0, len(threads))
	for _, thread := range threads {
		threadIDs = append(threadIDs, thread.ID)
	}
	writerObservations := make(map[string]WriterObservation)
	if catalog.WriterProbe != nil {
		writerObservations = catalog.WriterProbe.ObserveWriters(threadIDs)
	}
	snapshot := CatalogSnapshot{Sessions: make([]Session, 0, len(threads))}
	for _, thread := range threads {
		converted, err := FromAppServer(thread)
		if err != nil {
			snapshot.Warnings = append(snapshot.Warnings, err)
			continue
		}
		if observation, exists := writerObservations[converted.ID]; exists {
			converted.Writer = observation.Writer
			converted.WriterOwner = observation.Owner
		}
		turn, turnErr := catalog.API.LatestTurn(ctx, converted.ID)
		if turnErr != nil {
			snapshot.Warnings = append(snapshot.Warnings, fmt.Errorf("latest turn for %s: %w", converted.ID, turnErr))
		} else {
			converted.LatestTurn = turnEvidence(turn)
		}
		latestTurnFresh := catalog.updatedSinceLastSnapshot(converted.ID, thread.UpdatedAt)
		converted.Agent = ReduceAgentState(StateFacts{
			AppServerStatus: converted.AppServerStatus,
			ActiveFlags:     converted.ActiveFlags,
			OwnerAppServer:  catalog.OwnerStatusAuthoritative,
			Writer:          converted.Writer,
			LatestTurn:      converted.LatestTurn,
			LatestTurnFresh: latestTurnFresh,
		})
		snapshot.Sessions = append(snapshot.Sessions, converted)
	}
	return snapshot, nil
}

func (catalog *Catalog) updatedSinceLastSnapshot(threadID string, updatedAt int64) bool {
	catalog.mu.Lock()
	defer catalog.mu.Unlock()
	if catalog.lastUpdated == nil {
		catalog.lastUpdated = make(map[string]int64)
	}
	previous, observed := catalog.lastUpdated[threadID]
	catalog.lastUpdated[threadID] = updatedAt
	return observed && updatedAt > previous
}

// Rename delegates to app-server; callers update displayed state only on nil.
func (catalog *Catalog) Rename(ctx context.Context, threadID, name string) error {
	return catalog.API.SetThreadName(ctx, threadID, name)
}
