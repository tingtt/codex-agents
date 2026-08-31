//go:build darwin

package runtime

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"

	processinfo "github.com/tingtt/codex-agents/internal/process"
	"golang.org/x/sys/unix"
)

type darwinOwnerProvider struct {
	run       func(string, ...string) ([]byte, error)
	arguments func(int) (string, []string, error)
}

func platformOwnerProvider() OwnerProvider {
	return &darwinOwnerProvider{run: runCommandOutput, arguments: readDarwinProcessArguments}
}

func (provider *darwinOwnerProvider) Owners(path string, expected os.FileInfo) ([]ProcessEvidence, error) {
	current, err := os.Stat(path)
	if err != nil || !os.SameFile(expected, current) {
		return nil, errors.New("writer lock changed during owner discovery")
	}
	output, err := provider.run("lsof", "-FpcuLftn", "--", path)
	if err != nil {
		var exitError *exec.ExitError
		if errors.As(err, &exitError) && exitError.ExitCode() == 1 {
			return nil, nil
		}
		return nil, fmt.Errorf("inspect lock owner with lsof: %w", err)
	}
	candidates, err := parseDarwinLSOF(output)
	if err != nil {
		return nil, err
	}
	owners := make([]ProcessEvidence, 0, len(candidates))
	for _, candidate := range candidates {
		identity, err := processinfo.Observe(candidate.pid)
		if err != nil {
			return nil, fmt.Errorf("observe lsof owner %d: %w", candidate.pid, err)
		}
		if identity.UID != candidate.uid {
			return nil, errors.New("lsof owner UID changed during inspection")
		}
		executable, command, err := provider.arguments(candidate.pid)
		if err != nil {
			return nil, fmt.Errorf("inspect lsof owner command: %w", err)
		}
		if err := processinfo.Matches(identity); err != nil {
			return nil, fmt.Errorf("revalidate lsof owner: %w", err)
		}
		owners = append(owners, ProcessEvidence{
			Identity: identity, Executable: executable, Command: command,
		})
	}
	current, err = os.Stat(path)
	if err != nil || !os.SameFile(expected, current) {
		return nil, errors.New("writer lock changed after owner discovery")
	}
	return owners, nil
}

type darwinLSOFCandidate struct {
	pid  int
	uid  uint32
	path string
}

func parseDarwinLSOF(output []byte) ([]darwinLSOFCandidate, error) {
	var current *darwinLSOFCandidate
	all := make([]darwinLSOFCandidate, 0)
	flush := func() {
		if current != nil && current.pid > 0 && current.path != "" {
			all = append(all, *current)
		}
	}
	for _, line := range strings.Split(string(output), "\n") {
		if line == "" {
			continue
		}
		switch line[0] {
		case 'p':
			flush()
			pid, err := strconv.Atoi(line[1:])
			if err != nil || pid <= 0 {
				return nil, errors.New("lsof returned an invalid PID")
			}
			current = &darwinLSOFCandidate{pid: pid}
		case 'u':
			if current != nil {
				uid, err := strconv.ParseUint(line[1:], 10, 32)
				if err != nil {
					return nil, errors.New("lsof returned an invalid UID")
				}
				current.uid = uint32(uid)
			}
		case 'n':
			if current != nil {
				current.path = line[1:]
			}
		}
	}
	flush()
	return all, nil
}

func runCommandOutput(name string, arguments ...string) ([]byte, error) {
	return exec.Command(name, arguments...).Output()
}

func readDarwinProcessArguments(pid int) (string, []string, error) {
	data, err := unix.SysctlRaw("kern.procargs2", pid)
	if err != nil {
		return "", nil, err
	}
	return parseDarwinProcessArguments(data)
}

func parseDarwinProcessArguments(data []byte) (string, []string, error) {
	if len(data) < 4 {
		return "", nil, errors.New("kern.procargs2 response is truncated")
	}
	argc := int(int32(binary.LittleEndian.Uint32(data[:4])))
	if argc <= 0 || argc > 4096 {
		return "", nil, errors.New("kern.procargs2 returned invalid argc")
	}
	data = data[4:]
	separator := bytes.IndexByte(data, 0)
	if separator <= 0 {
		return "", nil, errors.New("kern.procargs2 omitted executable path")
	}
	executable := string(data[:separator])
	data = data[separator+1:]
	for len(data) > 0 && data[0] == 0 {
		data = data[1:]
	}
	arguments := make([]string, 0, argc)
	for len(arguments) < argc {
		separator = bytes.IndexByte(data, 0)
		if separator < 0 {
			return "", nil, errors.New("kern.procargs2 arguments are truncated")
		}
		arguments = append(arguments, string(data[:separator]))
		data = data[separator+1:]
	}
	return executable, arguments, nil
}
