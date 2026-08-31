//go:build integration && darwin

package darwin

import (
	"runtime"
	"testing"
)

func TestDarwinIntegrationSuiteRunsNatively(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Fatalf("Darwin integration suite ran on %s", runtime.GOOS)
	}
}
