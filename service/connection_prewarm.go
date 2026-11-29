package service

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/relaykit/dto"
)

const (
	connectionPrewarmPoolSize     = 2
	connectionPrewarmRefresh      = 10 * time.Second
	connectionPrewarmMaxConnAge   = 15 * time.Second
	connectionPrewarmDialTimeout  = 10 * time.Second
	connectionPrewarmSyncInterval = 30 * time.Second
)

type prewarmConn struct {
	conn      net.Conn
	createdAt time.Time
}

type prewarmPool struct {
	addr      string
	tlsConfig *tls.Config
	dial      func(context.Context, string, string) (net.Conn, error)
	conns     chan prewarmConn
	wake      chan struct{}
	stop      chan struct{}
	stopOnce  sync.Once
	closed    atomic.Bool
}

func newPrewarmPool(spec prewarmSpec) *prewarmPool {
	p := &prewarmPool{
		addr:      spec.addr,
		tlsConfig: spec.tlsConfig,
		dial:      spec.dial,
		conns:     make(chan prewarmConn, connectionPrewarmPoolSize),
		wake:      make(chan struct{}, 1),
		stop:      make(chan struct{}),
	}
	go p.run()
	return p
}

func (p *prewarmPool) run() {
	defer p.closeIdle()
	for {
		p.fill()
		timer := time.NewTimer(connectionPrewarmRefresh)
		select {
		case <-p.wake:
			if !timer.Stop() {
				<-timer.C
			}
		case <-timer.C:
		case <-p.stop:
			return
		}
	}
}

func (p *prewarmPool) fill() {
	p.prune()
	for !p.closed.Load() && len(p.conns) < cap(p.conns) {
		ctx, cancel := context.WithTimeout(context.Background(), connectionPrewarmDialTimeout)
		conn, err := p.dial(ctx, "tcp", p.addr)
		if err != nil {
			cancel()
			return
		}
		if p.tlsConfig != nil {
			tlsConn := tls.Client(conn, p.tlsConfig.Clone())
			if err := tlsConn.HandshakeContext(ctx); err != nil {
				cancel()
				_ = conn.Close()
				return
			}
			conn = tlsConn
		}
		cancel()
		select {
		case p.conns <- prewarmConn{conn: conn, createdAt: time.Now()}:
		default:
			_ = conn.Close()
			return
		}
	}
}

func (p *prewarmPool) prune() {
	keep := make([]prewarmConn, 0, cap(p.conns))
	for {
		select {
		case pc := <-p.conns:
			if pc.conn == nil {
				continue
			}
			if time.Since(pc.createdAt) > connectionPrewarmMaxConnAge || !connectionPrewarmConnHealthy(pc.conn) {
				_ = pc.conn.Close()
				continue
			}
			keep = append(keep, pc)
		default:
			for _, pc := range keep {
				select {
				case p.conns <- pc:
				default:
					_ = pc.conn.Close()
				}
			}
			return
		}
	}
}

func (p *prewarmPool) take() net.Conn {
	for {
		if p.closed.Load() {
			return nil
		}
		select {
		case pc := <-p.conns:
			if pc.conn == nil {
				return nil
			}
			if p.closed.Load() {
				_ = pc.conn.Close()
				return nil
			}
			if time.Since(pc.createdAt) > connectionPrewarmMaxConnAge || !connectionPrewarmConnHealthy(pc.conn) {
				_ = pc.conn.Close()
				p.wakeUp()
				continue
			}
			p.wakeUp()
			return pc.conn
		default:
			return nil
		}
	}
}

func (p *prewarmPool) wakeUp() {
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

func (p *prewarmPool) stopPool() {
	p.stopOnce.Do(func() {
		p.closed.Store(true)
		close(p.stop)
	})
}

func (p *prewarmPool) closeIdle() {
	p.closed.Store(true)
	for {
		select {
		case pc := <-p.conns:
			if pc.conn != nil {
				_ = pc.conn.Close()
			}
		default:
			return
		}
	}
}

type prewarmSpec struct {
	key        string
	addr       string
	tlsConfig  *tls.Config
	forceHTTP1 bool
	dial       func(context.Context, string, string) (net.Conn, error)
}

type prewarmManager struct {
	mu    sync.Mutex
	pools map[string]*prewarmPool
}

var connectionPrewarmManager = &prewarmManager{
	pools: make(map[string]*prewarmPool),
}

func (m *prewarmManager) take(scheme, addr string, tlsConfig *tls.Config, forceHTTP1 bool) net.Conn {
	if scheme == "https" {
		tlsConfig = prewarmTLSConfig(tlsConfig, addr, forceHTTP1)
	}
	key := connectionPrewarmKey(scheme, addr, tlsConfig, forceHTTP1)
	m.mu.Lock()
	pool, ok := m.pools[key]
	m.mu.Unlock()
	if !ok {
		// No pool means prewarm is disabled (or the startup sync has not run
		// yet). Never create pools from the request path: that keeps switch-off
		// semantics exact and makes the pool an optional fast path only.
		return nil
	}
	return pool.take()
}

func (m *prewarmManager) sync(desired map[string]prewarmSpec) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for key, pool := range m.pools {
		if _, ok := desired[key]; ok {
			continue
		}
		pool.stopPool()
		delete(m.pools, key)
	}
	for key, spec := range desired {
		if _, ok := m.pools[key]; ok {
			continue
		}
		m.pools[key] = newPrewarmPool(spec)
	}
}

func connectionPrewarmKey(scheme, addr string, tlsConfig *tls.Config, forceHTTP1 bool) string {
	insecure := tlsConfig != nil && tlsConfig.InsecureSkipVerify
	return fmt.Sprintf("%s|%s|http1=%t|insecure=%t", scheme, addr, forceHTTP1, insecure)
}

type connectionPrewarmDialer struct {
	baseDial   func(context.Context, string, string) (net.Conn, error)
	tlsConfig  *tls.Config
	forceHTTP1 bool
}

func (d *connectionPrewarmDialer) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	if conn := connectionPrewarmManager.take("http", addr, nil, d.forceHTTP1); conn != nil {
		return conn, nil
	}
	return d.baseDial(ctx, network, addr)
}

func (d *connectionPrewarmDialer) DialTLSContext(ctx context.Context, network, addr string) (net.Conn, error) {
	if conn := connectionPrewarmManager.take("https", addr, d.tlsConfig, d.forceHTTP1); conn != nil {
		return conn, nil
	}
	return d.dialTLS(ctx, addr)
}

func (d *connectionPrewarmDialer) dialTLS(ctx context.Context, addr string) (net.Conn, error) {
	rawConn, err := d.baseDial(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	tlsConfig := prewarmTLSConfig(d.tlsConfig, addr, d.forceHTTP1)
	tlsConn := tls.Client(rawConn, tlsConfig)
	if err := tlsConn.HandshakeContext(ctx); err != nil {
		_ = rawConn.Close()
		return nil, err
	}
	return tlsConn, nil
}

func prewarmTLSConfig(base *tls.Config, addr string, forceHTTP1 bool) *tls.Config {
	var cfg *tls.Config
	if base != nil {
		cfg = base.Clone()
	} else if common.TLSInsecureSkipVerify {
		cfg = common.InsecureTLSConfig.Clone()
	} else {
		cfg = &tls.Config{}
	}
	if cfg.ServerName == "" {
		host, _, err := net.SplitHostPort(addr)
		if err == nil {
			cfg.ServerName = host
		}
	}
	if forceHTTP1 {
		cfg.NextProtos = []string{"http/1.1"}
	} else {
		cfg.NextProtos = []string{"h2", "http/1.1"}
	}
	if cfg.ClientSessionCache == nil {
		cfg.ClientSessionCache = tls.NewLRUClientSessionCache(32)
	}
	return cfg
}

func applyConnectionPrewarm(transport *http.Transport, policy HTTPTransportPolicy) {
	if transport == nil || !policy.Prewarm {
		return
	}
	if environmentProxyConfigured() {
		warnConnectionPrewarmEnvProxyOnce()
		return
	}
	// Connection prewarm dials the upstream directly. Explicit channel proxies
	// have already disabled policy.Prewarm in GetHttpClientWithProxySettings.
	transport.Proxy = nil
	baseDial := transport.DialContext
	if baseDial == nil {
		dialer := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
		baseDial = dialer.DialContext
	}
	dialer := &connectionPrewarmDialer{
		baseDial:   baseDial,
		tlsConfig:  transport.TLSClientConfig,
		forceHTTP1: policy.Protocol == dto.HTTPProtocolHTTP1,
	}
	transport.DialContext = dialer.DialContext
	transport.DialTLSContext = dialer.DialTLSContext
}

var connectionPrewarmEnvProxyWarning sync.Once

func warnConnectionPrewarmEnvProxyOnce() {
	connectionPrewarmEnvProxyWarning.Do(func() {
		logger.LogWarn(context.Background(), "upstream connection prewarm disabled because HTTP_PROXY/HTTPS_PROXY/ALL_PROXY is configured")
	})
}

func environmentProxyConfigured() bool {
	for _, key := range []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "http_proxy", "https_proxy", "all_proxy"} {
		if strings.TrimSpace(os.Getenv(key)) != "" {
			return true
		}
	}
	return false
}

// StartConnectionPrewarm starts the background reconciler that keeps pools for
// channels with upstream connection prewarm enabled. It is safe to call more
// than once; only the first call starts the goroutine.
func StartConnectionPrewarm() {
	connectionPrewarmStartOnce.Do(func() {
		go func() {
			syncConnectionPrewarmFromDB()
			ticker := time.NewTicker(connectionPrewarmSyncInterval)
			defer ticker.Stop()
			for range ticker.C {
				syncConnectionPrewarmFromDB()
			}
		}()
	})
}

var connectionPrewarmStartOnce sync.Once

func syncConnectionPrewarmFromDB() {
	if model.DB == nil {
		return
	}
	channels, err := model.GetAllChannels(0, 0, true, true)
	if err != nil {
		logger.LogWarn(context.Background(), fmt.Sprintf("upstream connection prewarm channel sync failed: %v", err))
		return
	}
	connectionPrewarmManager.sync(connectionPrewarmSpecsFromChannels(channels))
}

func connectionPrewarmSpecsFromChannels(channels []*model.Channel) map[string]prewarmSpec {
	specs := make(map[string]prewarmSpec)
	if environmentProxyConfigured() {
		warnConnectionPrewarmEnvProxyOnce()
		return specs
	}
	for _, channel := range channels {
		if channel == nil || channel.Status != common.ChannelStatusEnabled {
			continue
		}
		setting := channel.GetSetting()
		if !setting.UpstreamConnectionPrewarmEnabled || strings.TrimSpace(setting.Proxy) != "" {
			continue
		}
		baseURL := strings.TrimSpace(channel.GetBaseURL())
		parsedURL, err := url.Parse(baseURL)
		if err != nil || parsedURL.Host == "" {
			continue
		}
		scheme := strings.ToLower(parsedURL.Scheme)
		if scheme != "http" && scheme != "https" {
			continue
		}
		policy := NormalizeHTTPTransportPolicy(setting)
		addr := prewarmAddress(parsedURL)
		var tlsConfig *tls.Config
		if scheme == "https" {
			tlsConfig = prewarmTLSConfig(nil, addr, policy.Protocol == dto.HTTPProtocolHTTP1)
		}
		dialer := &net.Dialer{Timeout: connectionPrewarmDialTimeout, KeepAlive: 30 * time.Second}
		key := connectionPrewarmKey(scheme, addr, tlsConfig, policy.Protocol == dto.HTTPProtocolHTTP1)
		specs[key] = prewarmSpec{
			key:        key,
			addr:       addr,
			tlsConfig:  tlsConfig,
			forceHTTP1: policy.Protocol == dto.HTTPProtocolHTTP1,
			dial:       dialer.DialContext,
		}
	}
	return specs
}

func prewarmAddress(parsedURL *url.URL) string {
	port := parsedURL.Port()
	if port == "" {
		if strings.EqualFold(parsedURL.Scheme, "https") {
			port = "443"
		} else {
			port = "80"
		}
	}
	return net.JoinHostPort(parsedURL.Hostname(), port)
}
