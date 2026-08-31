//go:build darwin

package supervisor

import (
	"net"

	"golang.org/x/sys/unix"
)

func platformPeerUID(conn *net.UnixConn) (uint32, error) {
	raw, err := conn.SyscallConn()
	if err != nil {
		return 0, err
	}
	var (
		uid        uint32
		controlErr error
	)
	err = raw.Control(func(fd uintptr) {
		credential, err := unix.GetsockoptXucred(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
		if err != nil {
			controlErr = err
			return
		}
		uid = credential.Uid
	})
	if err != nil {
		return 0, err
	}
	return uid, controlErr
}
