package appserver

import "testing"

func TestCommandModesUseArgumentArrays(t *testing.T) {
	proxy, err := ProxyCommand("/opt/bin/codex")
	if err != nil {
		t.Fatal(err)
	}
	if got := proxy.Args; len(got) != 3 || got[0] != "/opt/bin/codex" || got[1] != "app-server" || got[2] != "proxy" {
		t.Fatalf("ProxyCommand args = %q", got)
	}
	isolated, err := IsolatedCommand("/opt/bin/codex")
	if err != nil {
		t.Fatal(err)
	}
	if got := isolated.Args; len(got) != 3 || got[2] != "--stdio" {
		t.Fatalf("IsolatedCommand args = %q", got)
	}
}
