//go:build linux

package service

import (
	"crypto/tls"
	"net"
	"syscall"

	"golang.org/x/sys/unix"
)

// connectionPrewarmConnHealthy reports whether the peer has already closed or
// reset the connection. It uses a zero-timeout poll and never reads data, so it
// is safe for HTTP/2 connections that already have SETTINGS bytes buffered.
func connectionPrewarmConnHealthy(conn net.Conn) bool {
	rawConn := conn
	if tlsConn, ok := conn.(*tls.Conn); ok {
		rawConn = tlsConn.NetConn()
	}
	syscallConn, ok := rawConn.(syscall.Conn)
	if !ok {
		return true
	}
	raw, err := syscallConn.SyscallConn()
	if err != nil {
		return true
	}
	healthy := true
	if err := raw.Control(func(fd uintptr) {
		pollFds := []unix.PollFd{{
			Fd:     int32(fd),
			Events: unix.POLLIN | unix.POLLRDHUP,
		}}
		n, err := unix.Poll(pollFds, 0)
		if err != nil || n == 0 {
			return
		}
		if pollFds[0].Revents&(unix.POLLHUP|unix.POLLERR|unix.POLLNVAL|unix.POLLRDHUP) != 0 {
			healthy = false
		}
	}); err != nil {
		return true
	}
	return healthy
}
