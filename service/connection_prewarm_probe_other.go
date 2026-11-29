//go:build !linux

package service

import "net"

// connectionPrewarmConnHealthy is a conservative fallback on platforms without
// poll(2); stale connections are bounded by the pool's maximum age instead.
func connectionPrewarmConnHealthy(net.Conn) bool {
	return true
}
