package appserver

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

// BinaryVersion obtains compatibility evidence from the same codex executable
// used to start the proxy or isolated app-server.
func BinaryVersion(ctx context.Context, codexPath string) (string, error) {
	if codexPath == "" {
		return "", errors.New("codex binary path is required")
	}
	output, err := exec.CommandContext(ctx, codexPath, "--version").Output()
	if err != nil {
		return "", fmt.Errorf("read codex version: %w", err)
	}
	return parseBinaryVersion(string(output))
}

func parseBinaryVersion(output string) (string, error) {
	fields := strings.Fields(output)
	if len(fields) != 2 || fields[0] != "codex-cli" || fields[1] == "" {
		return "", fmt.Errorf("unrecognized codex version output %q", strings.TrimSpace(output))
	}
	return fields[1], nil
}
