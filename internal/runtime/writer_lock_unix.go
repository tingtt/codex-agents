//go:build darwin || linux

package runtime

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	processinfo "github.com/tingtt/codex-agents/internal/process"
	"github.com/tingtt/codex-agents/internal/protocol"
	"github.com/tingtt/codex-agents/internal/session"
	"golang.org/x/sys/unix"
)

const (
	writerLockDirectory    = "thread-writer-locks"
	writerCoordinationLock = ".coordination.lock"
)

type OwnerCategory string

const (
	OwnerDirectCLI OwnerCategory = "directCLI"
	OwnerShared    OwnerCategory = "sharedAppServer"
	OwnerUnknown   OwnerCategory = "unknown"
)

// ProcessEvidence is a revalidated process snapshot for an active lock.
type ProcessEvidence struct {
	Identity   processinfo.Identity
	Executable string
	Command    []string
}

type activeLock struct {
	threadID string
	owners   []ProcessEvidence
}

// OwnerProvider resolves processes that both match platform lock evidence and
// still reference the same lock file identity.
type OwnerProvider interface {
	Owners(string, os.FileInfo) ([]ProcessEvidence, error)
}

// WriterLockProbe proves writer absence through non-blocking lock acquisition,
// then delegates contended lock ownership to a platform provider.
type WriterLockProbe struct {
	mu         sync.RWMutex
	codexHome  string
	provider   OwnerProvider
	matches    func(processinfo.Identity) error
	currentPID func() int
	currentUID func() uint32
}

func NewWriterLockProbe(provider OwnerProvider) *WriterLockProbe {
	return &WriterLockProbe{provider: provider}
}

func (probe *WriterLockProbe) SetCodexHome(path string) {
	probe.mu.Lock()
	probe.codexHome = filepath.Clean(path)
	probe.mu.Unlock()
}

// ObserveWriters returns one coherent writer snapshot for the requested
// threads. Missing results must be treated as Unknown by callers.
func (probe *WriterLockProbe) ObserveWriters(threadIDs []string) map[string]session.WriterObservation {
	results := make(map[string]session.WriterObservation, len(threadIDs))
	probe.mu.RLock()
	home, provider := probe.codexHome, probe.provider
	matches, currentPID, currentUID := probe.matches, probe.currentPID, probe.currentUID
	probe.mu.RUnlock()
	if provider == nil {
		provider = platformOwnerProvider()
	}
	if matches == nil {
		matches = processinfo.Matches
	}
	if currentPID == nil {
		currentPID = os.Getpid
	}
	if currentUID == nil {
		currentUID = func() uint32 { return uint32(os.Getuid()) }
	}
	if !filepath.IsAbs(home) {
		return unknownResults(threadIDs, "Codex home is unavailable")
	}
	directory := filepath.Join(home, writerLockDirectory)
	info, err := os.Lstat(directory)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return unknownResults(threadIDs, "writer lock layout is unavailable")
	}

	active := make([]activeLock, 0)
	requestedThreads := make(map[string]struct{}, len(threadIDs))
	for _, requested := range threadIDs {
		identity, parseErr := protocol.ParseProcessID(requested)
		if parseErr != nil {
			results[requested] = unknownObservation("invalid thread identity")
			continue
		}
		threadID := identity.String()
		requestedThreads[threadID] = struct{}{}
		path := filepath.Join(directory, threadID+".lock")
		lockInfo, state, stateErr := inspectLock(path)
		if stateErr != nil {
			results[threadID] = unknownObservation(stateErr.Error())
			continue
		}
		if state == lockAvailable {
			results[threadID] = session.WriterObservation{Writer: session.WriterEvidence{State: session.WriterNone, Source: "writer lock is available"}}
			continue
		}
		owners, ownerErr := provider.Owners(path, lockInfo)
		if ownerErr != nil || len(owners) != 1 {
			source := "active writer owner is ambiguous"
			if ownerErr != nil {
				source = "active writer owner cannot be inspected"
			}
			results[threadID] = unknownObservation(source)
			continue
		}
		active = append(active, activeLock{threadID: threadID, owners: owners})
	}
	if len(active) > 0 {
		var complete bool
		active, complete = completeImpactSet(directory, active, provider)
		if !complete {
			for _, lock := range active {
				if _, requested := requestedThreads[lock.threadID]; requested {
					results[lock.threadID] = unknownObservation("complete writer lock impact cannot be verified")
				}
			}
			return results
		}
	}

	byOwner := make(map[processinfo.Identity][]string)
	ownerEvidence := make(map[processinfo.Identity]ProcessEvidence)
	conflictedOwners := make(map[processinfo.Identity]bool)
	for _, lock := range active {
		owner := lock.owners[0]
		if owner.Identity.PID == currentPID() || owner.Identity.UID != currentUID() || matches(owner.Identity) != nil {
			results[lock.threadID] = unknownObservation("writer process identity is not trustworthy")
			continue
		}
		byOwner[owner.Identity] = append(byOwner[owner.Identity], lock.threadID)
		if previous, exists := ownerEvidence[owner.Identity]; exists &&
			(previous.Executable != owner.Executable || !slices.Equal(previous.Command, owner.Command)) {
			conflictedOwners[owner.Identity] = true
		}
		ownerEvidence[owner.Identity] = owner
	}
	for identity, locks := range byOwner {
		locks = slices.Compact(slices.Sorted(slices.Values(locks)))
		if conflictedOwners[identity] {
			for _, threadID := range locks {
				results[threadID] = unknownObservation("writer process evidence changed during snapshot")
			}
			continue
		}
		owner := ownerEvidence[identity]
		category := classifyOwner(owner)
		writer := session.WriterUnknown
		source := "active writer is not a supported Codex process"
		switch category {
		case OwnerDirectCLI:
			writer, source = session.WriterCLI, "verified external Codex CLI writer"
		case OwnerShared:
			writer, source = session.WriterShared, "verified shared app-server writer"
		}
		ownerSnapshot := &session.WriterOwnerEvidence{
			Category: string(category), PID: identity.PID, StartTime: identity.StartTime, UID: identity.UID,
			Executable: owner.Executable, Command: append([]string(nil), owner.Command...), ThreadIDs: append([]string(nil), locks...),
		}
		for _, threadID := range locks {
			copy := *ownerSnapshot
			copy.Command = append([]string(nil), ownerSnapshot.Command...)
			copy.ThreadIDs = append([]string(nil), ownerSnapshot.ThreadIDs...)
			results[threadID] = session.WriterObservation{Writer: session.WriterEvidence{State: writer, Source: source}, Owner: &copy}
		}
	}
	return results
}

func completeImpactSet(directory string, active []activeLock, provider OwnerProvider) ([]activeLock, bool) {
	targets := make(map[processinfo.Identity]struct{}, len(active))
	seen := make(map[string]struct{}, len(active))
	for _, lock := range active {
		targets[lock.owners[0].Identity] = struct{}{}
		seen[lock.threadID] = struct{}{}
	}
	entries, err := os.ReadDir(directory)
	if err != nil {
		return active, false
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".lock") {
			continue
		}
		// Codex serializes updates to the directory with this control lock. It
		// never represents a thread writer and therefore is not part of an
		// owner's impact set. Other unknown *.lock names remain fail-closed.
		if entry.Name() == writerCoordinationLock {
			continue
		}
		threadID := strings.TrimSuffix(entry.Name(), ".lock")
		identity, err := protocol.ParseProcessID(threadID)
		if err != nil || identity.String() != threadID {
			return active, false
		}
		if _, exists := seen[threadID]; exists {
			continue
		}
		path := filepath.Join(directory, entry.Name())
		info, state, err := inspectLock(path)
		if err != nil {
			return active, false
		}
		if state == lockAvailable {
			continue
		}
		owners, err := provider.Owners(path, info)
		if err != nil || len(owners) != 1 {
			return active, false
		}
		if _, related := targets[owners[0].Identity]; related {
			active = append(active, activeLock{threadID: threadID, owners: owners})
		}
	}
	return active, true
}

// ObserveWriter is a convenience wrapper for one-row callers and tests.
func (probe *WriterLockProbe) ObserveWriter(threadID string) session.WriterEvidence {
	observation, exists := probe.ObserveWriters([]string{threadID})[threadID]
	if !exists {
		return session.WriterEvidence{State: session.WriterUnknown, Source: "writer observation is unavailable"}
	}
	return observation.Writer
}

type lockState uint8

const (
	lockAvailable lockState = iota
	lockContended
)

func inspectLock(path string) (os.FileInfo, lockState, error) {
	linkInfo, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, lockAvailable, nil
	}
	if err != nil {
		return nil, lockAvailable, errors.New("writer lock cannot be inspected")
	}
	if linkInfo.Mode()&os.ModeSymlink != 0 || !linkInfo.Mode().IsRegular() {
		return nil, lockAvailable, errors.New("writer lock is not a trusted regular file")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, lockAvailable, errors.New("writer lock cannot be inspected")
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, lockAvailable, errors.New("writer lock identity is unavailable")
	}
	if err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		if errors.Is(err, unix.EWOULDBLOCK) || errors.Is(err, unix.EAGAIN) {
			return info, lockContended, nil
		}
		return nil, lockAvailable, errors.New("writer lock semantics are unavailable")
	}
	_ = unix.Flock(int(file.Fd()), unix.LOCK_UN)
	return info, lockAvailable, nil
}

func classifyOwner(owner ProcessEvidence) OwnerCategory {
	executable := strings.ToLower(filepath.Base(owner.Executable))
	if executable != "codex" {
		return OwnerUnknown
	}
	for _, argument := range owner.Command[1:] {
		lower := strings.ToLower(argument)
		if lower == "app-server" || strings.Contains(lower, "app-server") || strings.Contains(lower, "vscode") {
			return OwnerShared
		}
	}
	if len(owner.Command) == 0 {
		return OwnerUnknown
	}
	return OwnerDirectCLI
}

func unknownResults(threadIDs []string, source string) map[string]session.WriterObservation {
	results := make(map[string]session.WriterObservation, len(threadIDs))
	for _, threadID := range threadIDs {
		results[threadID] = unknownObservation(source)
	}
	return results
}

func unknownObservation(source string) session.WriterObservation {
	return session.WriterObservation{Writer: session.WriterEvidence{State: session.WriterUnknown, Source: source}}
}
