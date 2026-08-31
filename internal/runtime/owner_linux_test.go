//go:build linux

package runtime

import "testing"

func TestParseProcLocksMatchesDeviceAndIgnoresBlockedWaiter(t *testing.T) {
	data := []byte("1: FLOCK ADVISORY WRITE 42 08:01:99 0 EOF\n1: -> FLOCK ADVISORY WRITE 43 08:01:99 0 EOF\n2: POSIX ADVISORY WRITE 44 08:02:100 0 EOF\n")
	pids, err := parseProcLocks(data, 8, 1, 99)
	if err != nil {
		t.Fatal(err)
	}
	if len(pids) != 1 || pids[0] != 42 {
		t.Fatalf("pids=%v", pids)
	}
}

func TestSplitNullArguments(t *testing.T) {
	arguments := splitNullArguments([]byte("codex\x00resume\x00thread\x00"))
	if len(arguments) != 3 || arguments[1] != "resume" {
		t.Fatalf("arguments=%v", arguments)
	}
}
