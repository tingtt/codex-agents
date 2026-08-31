//go:build darwin || linux

package runtime

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	processinfo "github.com/tingtt/codex-agents/internal/process"
	"github.com/tingtt/codex-agents/internal/session"
	"golang.org/x/sys/unix"
)

const writerProbeThreadID = "123e4567-e89b-12d3-a456-426614174000"
const writerProbeForkID = "223e4567-e89b-12d3-a456-426614174000"

type fixtureOwnerProvider struct {
	owners map[string][]ProcessEvidence
	err    error
}

func (provider fixtureOwnerProvider) Owners(path string, _ os.FileInfo) ([]ProcessEvidence, error) {
	return append([]ProcessEvidence(nil), provider.owners[path]...), provider.err
}

func TestWriterLockProbeDistinguishesAvailableAndContendedLock(t *testing.T) {
	home := t.TempDir()
	directory := filepath.Join(home, writerLockDirectory)
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, writerProbeThreadID+".lock")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	probe := &WriterLockProbe{}
	probe.SetCodexHome(home)
	if got := probe.ObserveWriter(writerProbeThreadID); got.State != session.WriterNone {
		t.Fatalf("available lock state = %s, want none", got.State)
	}
	owner, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	if err := unix.Flock(int(owner.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	defer unix.Flock(int(owner.Fd()), unix.LOCK_UN)
	if got := probe.ObserveWriter(writerProbeThreadID); got.State != session.WriterUnknown {
		t.Fatalf("contended lock state = %s, want unknown", got.State)
	}
}

func TestWriterLockProbeRequiresRecognizedDirectory(t *testing.T) {
	probe := &WriterLockProbe{}
	probe.SetCodexHome(t.TempDir())
	if got := probe.ObserveWriter(writerProbeThreadID); got.State != session.WriterUnknown {
		t.Fatalf("missing layout state = %s, want unknown", got.State)
	}
}

func TestWriterLockProbeTreatsMissingFileInRecognizedDirectoryAsNone(t *testing.T) {
	home := t.TempDir()
	if err := os.Mkdir(filepath.Join(home, writerLockDirectory), 0o700); err != nil {
		t.Fatal(err)
	}
	probe := &WriterLockProbe{}
	probe.SetCodexHome(home)
	if got := probe.ObserveWriter(writerProbeThreadID); got.State != session.WriterNone {
		t.Fatalf("missing lock state = %s, want none", got.State)
	}
}

func TestWriterLockProbeClassifiesOneDirectCLIWithMultipleLocks(t *testing.T) {
	home, paths, release := holdFixtureLocks(t, writerProbeThreadID, writerProbeForkID)
	defer release()
	if err := os.WriteFile(filepath.Join(home, writerLockDirectory, writerCoordinationLock), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	identity := processinfo.Identity{PID: 700, StartTime: 123, UID: 501}
	owner := ProcessEvidence{Identity: identity, Executable: "/usr/local/bin/codex", Command: []string{"codex", "resume", writerProbeThreadID}}
	probe := fixtureProbe(home, fixtureOwnerProvider{owners: map[string][]ProcessEvidence{paths[0]: {owner}, paths[1]: {owner}}})
	observed := probe.ObserveWriters([]string{writerProbeThreadID})
	row := observed[writerProbeThreadID]
	if row.Writer.State != session.WriterCLI || row.Owner == nil || row.Owner.Category != string(OwnerDirectCLI) || len(row.Owner.ThreadIDs) != 2 {
		t.Fatalf("direct CLI observation = %+v", row)
	}
}

func TestWriterLockProbeStillRejectsUnknownNonThreadLock(t *testing.T) {
	home, paths, release := holdFixtureLocks(t, writerProbeThreadID)
	defer release()
	if err := os.WriteFile(filepath.Join(home, writerLockDirectory, "unexpected.lock"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	owner := ProcessEvidence{
		Identity:   processinfo.Identity{PID: 700, StartTime: 123, UID: 501},
		Executable: "/usr/local/bin/codex", Command: []string{"codex", "resume", writerProbeThreadID},
	}
	probe := fixtureProbe(home, fixtureOwnerProvider{owners: map[string][]ProcessEvidence{paths[0]: {owner}}})
	if got := probe.ObserveWriter(writerProbeThreadID); got.State != session.WriterUnknown {
		t.Fatalf("unknown non-thread lock state = %s, want unknown", got.State)
	}
}

func TestWriterLockProbeClassifiesSharedAndRejectsWrapper(t *testing.T) {
	home, paths, release := holdFixtureLocks(t, writerProbeThreadID, writerProbeForkID)
	defer release()
	shared := ProcessEvidence{Identity: processinfo.Identity{PID: 701, StartTime: 124, UID: 501}, Executable: "/opt/codex", Command: []string{"codex", "app-server", "--stdio"}}
	wrapper := ProcessEvidence{Identity: processinfo.Identity{PID: 704, StartTime: 127, UID: 501}, Executable: "/usr/bin/node", Command: []string{"node", "codex.js", "resume"}}
	probe := fixtureProbe(home, fixtureOwnerProvider{owners: map[string][]ProcessEvidence{paths[0]: {shared}, paths[1]: {wrapper}}})
	observed := probe.ObserveWriters([]string{writerProbeThreadID, writerProbeForkID})
	if got := observed[writerProbeThreadID].Writer.State; got != session.WriterShared {
		t.Fatalf("app-server writer = %s, want shared", got)
	}
	if got := observed[writerProbeForkID].Writer.State; got != session.WriterUnknown {
		t.Fatalf("wrapper writer = %s, want unknown", got)
	}
}

func TestWriterLockProbeRejectsAmbiguousOwnerAndIdentityMismatch(t *testing.T) {
	home, paths, release := holdFixtureLocks(t, writerProbeThreadID, writerProbeForkID)
	defer release()
	first := ProcessEvidence{Identity: processinfo.Identity{PID: 702, StartTime: 125, UID: 501}, Executable: "/opt/codex", Command: []string{"codex"}}
	second := ProcessEvidence{Identity: processinfo.Identity{PID: 703, StartTime: 126, UID: 501}, Executable: "/opt/codex", Command: []string{"codex"}}
	probe := fixtureProbe(home, fixtureOwnerProvider{owners: map[string][]ProcessEvidence{paths[0]: {first, second}, paths[1]: {first}}})
	probe.matches = func(identity processinfo.Identity) error {
		if identity == first.Identity {
			return errors.New("PID reused")
		}
		return nil
	}
	observed := probe.ObserveWriters([]string{writerProbeThreadID, writerProbeForkID})
	if observed[writerProbeThreadID].Writer.State != session.WriterUnknown || observed[writerProbeForkID].Writer.State != session.WriterUnknown {
		t.Fatalf("unsafe observations = %+v", observed)
	}
}

func TestWriterLockProbeFallsBackOnProviderFailureAndSymlink(t *testing.T) {
	home, paths, release := holdFixtureLocks(t, writerProbeThreadID)
	probe := fixtureProbe(home, fixtureOwnerProvider{err: errors.New("permission denied")})
	if got := probe.ObserveWriter(writerProbeThreadID); got.State != session.WriterUnknown {
		t.Fatalf("provider failure state = %s, want unknown", got.State)
	}
	release()
	if err := os.Remove(paths[0]); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(home, "outside.lock")
	if err := os.WriteFile(target, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, paths[0]); err != nil {
		t.Fatal(err)
	}
	if got := probe.ObserveWriter(writerProbeThreadID); got.State != session.WriterUnknown {
		t.Fatalf("symlink lock state = %s, want unknown", got.State)
	}
}

func fixtureProbe(home string, provider OwnerProvider) *WriterLockProbe {
	probe := NewWriterLockProbe(provider)
	probe.SetCodexHome(home)
	probe.matches = func(processinfo.Identity) error { return nil }
	probe.currentPID = func() int { return -1 }
	probe.currentUID = func() uint32 { return 501 }
	return probe
}

func holdFixtureLocks(t *testing.T, threadIDs ...string) (string, []string, func()) {
	t.Helper()
	home := t.TempDir()
	directory := filepath.Join(home, writerLockDirectory)
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	paths := make([]string, 0, len(threadIDs))
	files := make([]*os.File, 0, len(threadIDs))
	for _, threadID := range threadIDs {
		path := filepath.Join(directory, threadID+".lock")
		file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		if err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
			t.Fatal(err)
		}
		paths, files = append(paths, path), append(files, file)
	}
	release := func() {
		for _, file := range files {
			_ = unix.Flock(int(file.Fd()), unix.LOCK_UN)
			_ = file.Close()
		}
	}
	return home, paths, release
}
