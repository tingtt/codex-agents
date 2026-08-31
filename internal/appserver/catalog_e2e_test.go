//go:build e2e

package appserver

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

const codexBinaryEnvironment = "CODEX_AGENTS_CODEX_BIN"

func TestInstalledCodexStableCatalogHandshake(t *testing.T) {
	codexPath := os.Getenv(codexBinaryEnvironment)
	if codexPath == "" {
		t.Skip("set CODEX_AGENTS_CODEX_BIN to run installed Codex contract smoke test")
	}
	command, err := IsolatedCommand(codexPath)
	if err != nil {
		t.Fatal(err)
	}
	codexHome := t.TempDir()
	command.Env = replaceEnvironment(os.Environ(), "CODEX_HOME", codexHome)
	transport, err := StartCommand(command)
	if err != nil {
		t.Fatal(err)
	}
	client := NewClient(transport)
	t.Cleanup(func() { _ = client.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	initialized, err := client.Initialize(ctx, "codex-agents-contract-test", "0.0.0-test")
	if err != nil {
		t.Fatal(err)
	}
	wantHome, err := os.Stat(codexHome)
	if err != nil {
		t.Fatal(err)
	}
	gotHome, err := os.Stat(initialized.CodexHome)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(gotHome, wantHome) {
		t.Fatalf("initialized codexHome = %q, want %q", initialized.CodexHome, codexHome)
	}
	threads, err := client.ListAllThreads(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(threads) != 0 {
		t.Fatalf("isolated temporary catalog returned %d threads", len(threads))
	}
}

func replaceEnvironment(environment []string, key, value string) []string {
	prefix := key + "="
	replaced := make([]string, 0, len(environment)+1)
	for _, entry := range environment {
		if !strings.HasPrefix(entry, prefix) {
			replaced = append(replaced, entry)
		}
	}
	return append(replaced, prefix+value)
}
