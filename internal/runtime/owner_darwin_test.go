//go:build darwin

package runtime

import (
	"encoding/binary"
	"testing"
)

func TestParseDarwinLSOFMachineOutput(t *testing.T) {
	output := []byte("p42\nccodex\nu501\nf3\ntREG\nn/private/tmp/writer.lock\n")
	candidates, err := parseDarwinLSOF(output)
	if err != nil {
		t.Fatal(err)
	}
	if len(candidates) != 1 || candidates[0].pid != 42 || candidates[0].uid != 501 {
		t.Fatalf("candidates=%+v", candidates)
	}
}

func TestParseDarwinProcessArguments(t *testing.T) {
	data := make([]byte, 4)
	binary.LittleEndian.PutUint32(data, 3)
	data = append(data, []byte("/opt/codex\x00\x00codex\x00app-server\x00--stdio\x00ENV=value\x00")...)
	executable, arguments, err := parseDarwinProcessArguments(data)
	if err != nil {
		t.Fatal(err)
	}
	if executable != "/opt/codex" || len(arguments) != 3 || arguments[1] != "app-server" {
		t.Fatalf("executable=%q arguments=%v", executable, arguments)
	}
}
