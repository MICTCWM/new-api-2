//go:build linux

package service

import (
	"net"
	"testing"
	"time"
)

func TestConnectionPrewarmConnHealthyDetectsClosedPeer(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()

	clientConn, err := net.Dial("tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer clientConn.Close()
	serverConn, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}

	if !connectionPrewarmConnHealthy(clientConn) {
		t.Fatal("fresh connection should be healthy")
	}
	_ = serverConn.Close()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if !connectionPrewarmConnHealthy(clientConn) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("closed peer was not detected")
}
