//go:build linux

package process

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"
)

// Observe reads stable identity evidence for a Linux process. StartTime is the
// kernel clock tick value from /proc/<pid>/stat field 22.
func Observe(pid int) (Identity, error) {
	path := fmt.Sprintf("/proc/%d/stat", pid)
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return Identity{}, ErrProcessNotFound
	}
	if err != nil {
		return Identity{}, fmt.Errorf("read Linux process %d stat: %w", pid, err)
	}
	closingParenthesis := strings.LastIndexByte(string(data), ')')
	if closingParenthesis < 0 || closingParenthesis+2 >= len(data) {
		return Identity{}, fmt.Errorf("malformed Linux process %d stat", pid)
	}
	fields := strings.Fields(string(data[closingParenthesis+2:]))
	const startTimeIndex = 19
	if len(fields) <= startTimeIndex {
		return Identity{}, fmt.Errorf("linux process %d stat has %d fields", pid, len(fields))
	}
	startTime, err := strconv.ParseUint(fields[startTimeIndex], 10, 64)
	if err != nil {
		return Identity{}, fmt.Errorf("parse Linux process %d start time: %w", pid, err)
	}

	var stat syscall.Stat_t
	if err := syscall.Stat(path, &stat); errors.Is(err, syscall.ENOENT) {
		return Identity{}, ErrProcessNotFound
	} else if err != nil {
		return Identity{}, fmt.Errorf("stat Linux process %d: %w", pid, err)
	}
	return Identity{PID: pid, StartTime: startTime, UID: stat.Uid}, nil
}
