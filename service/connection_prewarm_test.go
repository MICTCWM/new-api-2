package service

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
)

func waitForPrewarmConnections(t *testing.T, pool *prewarmPool, want int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if len(pool.conns) >= want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("prewarm pool did not reach %d connections, got %d", want, len(pool.conns))
}

func stopPrewarmManagerPools() {
	connectionPrewarmManager.mu.Lock()
	defer connectionPrewarmManager.mu.Unlock()
	for key, pool := range connectionPrewarmManager.pools {
		pool.stopPool()
		delete(connectionPrewarmManager.pools, key)
	}
}

func TestPrewarmPoolMaintainsReadyTLSConnections(t *testing.T) {
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "ok")
	}))
	defer upstream.Close()
	addr := strings.TrimPrefix(upstream.URL, "https://")
	tlsConfig := prewarmTLSConfig(&tls.Config{InsecureSkipVerify: true}, addr, true)
	dialer := &net.Dialer{Timeout: 2 * time.Second}
	pool := newPrewarmPool(prewarmSpec{
		key:        "test-ready",
		addr:       addr,
		tlsConfig:  tlsConfig,
		forceHTTP1: true,
		dial:       dialer.DialContext,
	})
	defer pool.stopPool()

	waitForPrewarmConnections(t, pool, connectionPrewarmPoolSize)

	conn := pool.take()
	if conn == nil {
		t.Fatal("expected a ready connection from the pool")
	}
	defer conn.Close()

	req, err := http.NewRequest(http.MethodGet, upstream.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := req.Write(conn); err != nil {
		t.Fatalf("write request over prewarmed connection: %v", err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), req)
	if err != nil {
		t.Fatalf("read response over prewarmed connection: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	if string(body) != "ok" {
		t.Fatalf("body = %q", body)
	}
}

func TestPrewarmDialerFallsBackWhenPoolCannotFill(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "fallback")
	}))
	defer upstream.Close()
	defer stopPrewarmManagerPools()
	addr := strings.TrimPrefix(upstream.URL, "http://")

	badDial := func(context.Context, string, string) (net.Conn, error) {
		return nil, errors.New("upstream dial failed")
	}
	key := connectionPrewarmKey("http", addr, nil, true)
	connectionPrewarmManager.sync(map[string]prewarmSpec{
		key: {key: key, addr: addr, dial: badDial},
	})
	// A broken pool must not block or fail the caller; take is non-blocking.
	if got := connectionPrewarmManager.take("http", addr, nil, true); got != nil {
		_ = got.Close()
		t.Fatal("expected an empty prewarm pool")
	}

	dialer := &connectionPrewarmDialer{
		baseDial:   (&net.Dialer{Timeout: 2 * time.Second}).DialContext,
		forceHTTP1: true,
	}
	conn, err := dialer.DialContext(context.Background(), "tcp", addr)
	if err != nil {
		t.Fatalf("fallback dial: %v", err)
	}
	defer conn.Close()
	if conn == nil {
		t.Fatal("expected a normal fallback connection")
	}
}

func TestApplyConnectionPrewarmKeepsHTTPFunctional(t *testing.T) {
	for _, key := range []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "http_proxy", "https_proxy", "all_proxy"} {
		t.Setenv(key, "")
	}
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "prewarmed")
	}))
	defer upstream.Close()

	transport := &http.Transport{
		TLSClientConfig:   &tls.Config{InsecureSkipVerify: true},
		ForceAttemptHTTP2: false,
	}
	applyConnectionPrewarm(transport, HTTPTransportPolicy{
		Protocol: "http1",
		Shards:   1,
		Prewarm:  true,
	})
	if transport.Proxy != nil {
		t.Fatal("prewarm transport must use direct dialing")
	}
	if transport.DialTLSContext == nil {
		t.Fatal("expected prewarm DialTLSContext")
	}

	client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
	resp, err := client.Get(upstream.URL)
	if err != nil {
		t.Fatalf("GET with prewarm transport: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	if string(body) != "prewarmed" {
		t.Fatalf("body = %q", body)
	}
	defer stopPrewarmManagerPools()
}

func testPrewarmTransportUsesPool(t *testing.T, upstream *httptest.Server, forceHTTP1 bool) {
	t.Helper()
	for _, key := range []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "http_proxy", "https_proxy", "all_proxy"} {
		t.Setenv(key, "")
	}
	defer stopPrewarmManagerPools()
	addr := strings.TrimPrefix(upstream.URL, "https://")

	var prewarmDials, normalDials atomic.Int32
	tlsConfig := prewarmTLSConfig(&tls.Config{InsecureSkipVerify: true}, addr, forceHTTP1)
	key := connectionPrewarmKey("https", addr, tlsConfig, forceHTTP1)
	connectionPrewarmManager.sync(map[string]prewarmSpec{
		key: {
			key:        key,
			addr:       addr,
			tlsConfig:  tlsConfig,
			forceHTTP1: forceHTTP1,
			dial: func(ctx context.Context, network, address string) (net.Conn, error) {
				prewarmDials.Add(1)
				return (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, network, address)
			},
		},
	})
	pool := connectionPrewarmManager.pools[key]
	waitForPrewarmConnections(t, pool, connectionPrewarmPoolSize)

	baseDial := func(ctx context.Context, network, address string) (net.Conn, error) {
		normalDials.Add(1)
		return (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, network, address)
	}
	transport := &http.Transport{
		DialContext:       baseDial,
		TLSClientConfig:   &tls.Config{InsecureSkipVerify: true},
		ForceAttemptHTTP2: !forceHTTP1,
	}
	protocol := "auto"
	if forceHTTP1 {
		protocol = "http1"
	}
	applyConnectionPrewarm(transport, HTTPTransportPolicy{Protocol: protocol, Shards: 1, Prewarm: true})

	client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
	resp, err := client.Get(upstream.URL)
	if err != nil {
		t.Fatalf("GET over prewarmed transport: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if got := normalDials.Load(); got != 0 {
		t.Fatalf("expected the request to use a prewarmed connection, normal dials = %d", got)
	}
	if got := prewarmDials.Load(); got < int32(connectionPrewarmPoolSize) {
		t.Fatalf("expected background prewarm dials, got %d", got)
	}
}

func TestPrewarmedHTTP1ConnectionIsUsedByTransport(t *testing.T) {
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "ok")
	}))
	defer upstream.Close()
	testPrewarmTransportUsesPool(t, upstream, true)
}

func TestPrewarmedHTTP2ConnectionIsUsedByTransport(t *testing.T) {
	upstream := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "ok")
	}))
	upstream.EnableHTTP2 = true
	upstream.StartTLS()
	defer upstream.Close()
	testPrewarmTransportUsesPool(t, upstream, false)
}

func TestPrewarmedHTTP2WithDefaultTLSConfig(t *testing.T) {
	for _, key := range []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "http_proxy", "https_proxy", "all_proxy"} {
		t.Setenv(key, "")
	}
	defer stopPrewarmManagerPools()
	oldInsecure := common.TLSInsecureSkipVerify
	common.TLSInsecureSkipVerify = true
	t.Cleanup(func() { common.TLSInsecureSkipVerify = oldInsecure })

	upstream := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "ok")
	}))
	upstream.EnableHTTP2 = true
	upstream.StartTLS()
	defer upstream.Close()
	addr := strings.TrimPrefix(upstream.URL, "https://")

	tlsConfig := prewarmTLSConfig(nil, addr, false)
	key := connectionPrewarmKey("https", addr, tlsConfig, false)
	connectionPrewarmManager.sync(map[string]prewarmSpec{
		key: {
			key:       key,
			addr:      addr,
			tlsConfig: tlsConfig,
			dial:      (&net.Dialer{Timeout: 2 * time.Second}).DialContext,
		},
	})
	waitForPrewarmConnections(t, connectionPrewarmManager.pools[key], connectionPrewarmPoolSize)

	var normalDials atomic.Int32
	transport := &http.Transport{
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			normalDials.Add(1)
			return (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, network, address)
		},
		ForceAttemptHTTP2: true,
	}
	applyConnectionPrewarm(transport, HTTPTransportPolicy{Protocol: "auto", Shards: 1, Prewarm: true})
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
	resp, err := client.Get(upstream.URL)
	if err != nil {
		t.Fatalf("GET with default TLS config: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if got := normalDials.Load(); got != 0 {
		t.Fatalf("expected prewarmed connection, normal dials = %d", got)
	}
}
