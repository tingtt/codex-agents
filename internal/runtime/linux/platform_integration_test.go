//go:build integration && linux

package linux

import (
	"runtime"
	"testing"
)

func TestLinuxIntegrationSuiteRunsNatively(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Fatalf("Linux integration suite ran on %s", runtime.GOOS)
	}
}
