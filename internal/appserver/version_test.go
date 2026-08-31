package appserver

import "testing"

func TestParseBinaryVersion(t *testing.T) {
	version, err := parseBinaryVersion("codex-cli 0.151.0\n")
	if err != nil {
		t.Fatal(err)
	}
	if version != "0.151.0" {
		t.Fatalf("version = %q", version)
	}
	if _, err := parseBinaryVersion("unexpected"); err == nil {
		t.Fatal("parseBinaryVersion() accepted malformed output")
	}
}
