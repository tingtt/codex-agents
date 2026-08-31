//go:build integration

package appserver

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"testing"
)

const commandTransportHelperEnv = "CODEX_AGENTS_APP_SERVER_TRANSPORT_HELPER"

func TestCommandTransportRoundTripAndGracefulClose(t *testing.T) {
	command := exec.Command(os.Args[0], "-test.run=TestCommandTransportHelper")
	command.Env = append(os.Environ(), commandTransportHelperEnv+"=1")
	transport, err := StartCommand(command)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := transport.Write([]byte("hello\n")); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(transport).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	if line != "echo:hello\n" {
		t.Fatalf("transport response = %q", line)
	}
	if err := transport.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestCommandTransportHelper(t *testing.T) {
	if os.Getenv(commandTransportHelperEnv) != "1" {
		return
	}
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		fmt.Fprintf(os.Stdout, "echo:%s\n", scanner.Text())
	}
}
