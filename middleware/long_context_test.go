package middleware

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/andybalholm/brotli"
	"github.com/gin-gonic/gin"
	"github.com/klauspost/compress/zstd"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sync/semaphore"
)

func longContextFixture(t *testing.T) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	withAdmissionConfig(t, common.PerformanceMonitorConfig{Enabled: true, AdmissionEnabled: true, AdmissionMaxConcurrent: 2, AdmissionMaxPerUser: 2})
	t.Setenv("LONG_CONTEXT_ADMISSION_ENABLED", "true")
	t.Setenv("LONG_CONTEXT_THRESHOLD_KB", "1")
	t.Setenv("LONG_CONTEXT_MAX_CONCURRENT", "2")
	t.Setenv("LONG_CONTEXT_BUDGET_MB", "1")
	t.Setenv("LONG_CONTEXT_WAITING_ROOM", "1")
	t.Setenv("LONG_CONTEXT_WAIT_SECONDS", "45")
}

func longContextRouter(gate *longContextGate, handler gin.HandlerFunc) *gin.Engine {
	router := gin.New()
	router.Use(decompressRequestMiddleware(gate), BodyStorageCleanup(), systemPerformanceCheck(gate))
	router.POST("/*path", handler)
	return router
}

func longContextJSON(size int) string {
	const body = `{"model":"m","stream":true}`
	return body + strings.Repeat(" ", size-len(body))
}

func longContextRequest(t *testing.T, size int, encoding string) *http.Request {
	t.Helper()
	body := longContextJSON(size)
	var buf bytes.Buffer
	var compressor io.WriteCloser
	switch encoding {
	case "gzip":
		compressor = gzip.NewWriter(&buf)
	case "br":
		compressor = brotli.NewWriterLevel(&buf, 1)
	case "zstd":
		var err error
		compressor, err = zstd.NewWriter(&buf, zstd.WithEncoderConcurrency(1))
		require.NoError(t, err)
	}
	if compressor != nil {
		_, err := io.WriteString(compressor, body)
		require.NoError(t, err)
		require.NoError(t, compressor.Close())
		body = buf.String()
	}
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	switch encoding {
	case "chunked":
		req.TransferEncoding = []string{"chunked"}
		req.ContentLength = 1 // chunked 优先于不可信长度
	case "unknown":
		req.ContentLength = -1
	default:
		if compressor != nil {
			req.Header.Set("Content-Encoding", encoding)
		}
	}
	return req
}

func serveLongContext(router http.Handler, req *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

func TestLongContextQueueDoesNotTakeOrdinarySlots(t *testing.T) {
	for _, resource := range []string{"concurrency", "bytes"} {
		t.Run(resource, func(t *testing.T) {
			longContextFixture(t)
			size := 1 << 20
			if resource == "concurrency" {
				t.Setenv("LONG_CONTEXT_MAX_CONCURRENT", "1")
				size = 1024
			}
			synctest.Test(t, func(t *testing.T) {
				release := make(chan struct{})
				defer func() {
					if release != nil {
						close(release)
					}
				}()
				router := longContextRouter(newLongContextGate(), func(c *gin.Context) {
					_, err := getModelFromJSONBody(c)
					assert.NoError(t, err)
					_, heavy := c.Get(common.KeyLongContextCounter)
					if c.GetHeader("Hold") != "" {
						assert.True(t, heavy)
						<-release
					}
					if heavy {
						c.Status(http.StatusCreated)
					} else {
						c.Status(http.StatusNoContent)
					}
				})
				first := longContextRequest(t, size, "")
				first.Header.Set("Hold", "yes")
				done := make(chan *httptest.ResponseRecorder, 1)
				go func() { done <- serveLongContext(router, first) }()
				synctest.Wait()
				require.Equal(t, 1, common.GetAdmissionStats().Active)

				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				pending := longContextRequest(t, 1024, "").WithContext(ctx)
				unread := strings.NewReader(longContextJSON(1024))
				if resource == "concurrency" {
					// 未知长度排队时最多读取阈值；已知长度排队时不得读取任何正文。
					pending.ContentLength = -1
					unread = strings.NewReader(longContextJSON(2048))
				}
				pending.Body = io.NopCloser(unread)
				queued := make(chan *httptest.ResponseRecorder, 1)
				go func() { queued <- serveLongContext(router, pending) }()
				synctest.Wait()
				require.Empty(t, queued)
				assert.Equal(t, 1024, unread.Len())
				assert.Equal(t, 1, common.GetAdmissionStats().Active)
				full := serveLongContext(router, longContextRequest(t, 1024, ""))
				assert.Equal(t, http.StatusServiceUnavailable, full.Code)
				assert.Contains(t, full.Body.String(), "long_context_queue_full")
				assert.Equal(t, "1", full.Header().Get("Retry-After"))
				for _, encoding := range []string{"", "chunked", "gzip"} {
					short := serveLongContext(router, longContextRequest(t, 1023, encoding))
					assert.Equal(t, http.StatusNoContent, short.Code, encoding)
				}
				cancel()
				assert.Empty(t, (<-queued).Body.String())
				assert.Equal(t, 1024, unread.Len())
				timed := serveLongContext(router, longContextRequest(t, 1024, ""))
				assert.Equal(t, http.StatusServiceUnavailable, timed.Code)
				assert.Contains(t, timed.Body.String(), "long_context_timeout")
				assert.Equal(t, "1", timed.Header().Get("Retry-After"))
				next := longContextRequest(t, 1024, "")
				go func() { queued <- serveLongContext(router, next) }()
				synctest.Wait()
				require.Empty(t, queued)
				close(release)
				release = nil
				assert.Equal(t, http.StatusCreated, (<-done).Code)
				assert.Equal(t, http.StatusCreated, (<-queued).Code)
				assert.Zero(t, common.GetAdmissionStats().Active)
				assert.Equal(t, http.StatusCreated, serveLongContext(router, longContextRequest(t, 1<<20, "")).Code)
			})
		})
	}
}

func TestLongContextQueuedPrefixesLeaveProbesForShortRequests(t *testing.T) {
	longContextFixture(t)
	t.Setenv("LONG_CONTEXT_WAITING_ROOM", "4")
	synctest.Test(t, func(t *testing.T) {
		gate := newLongContextGate()
		gate.longPrefixes = semaphore.NewWeighted(2)
		require.True(t, gate.bytes.TryAcquire(gate.budget))
		defer gate.bytes.Release(gate.budget)
		router := longContextRouter(gate, func(c *gin.Context) {
			_, err := getModelFromJSONBody(c)
			assert.NoError(t, err)
			c.Status(http.StatusNoContent)
		})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan int, 2)
		for _, encoding := range []string{"chunked", "gzip"} {
			req := longContextRequest(t, 2048, encoding).WithContext(ctx)
			go func() { done <- serveLongContext(router, req).Code }()
		}
		synctest.Wait()
		require.Empty(t, done)
		full := serveLongContext(router, longContextRequest(t, 2048, "br"))
		assert.Equal(t, http.StatusServiceUnavailable, full.Code)
		assert.Contains(t, full.Body.String(), "long_context_queue_full")
		for _, encoding := range []string{"chunked", "gzip", "br", "zstd"} {
			assert.Equal(t, http.StatusNoContent, serveLongContext(router, longContextRequest(t, 1023, encoding)).Code)
		}
		assert.Empty(t, done)
		cancel()
		for range 2 {
			assert.Equal(t, 499, <-done)
		}
		require.True(t, gate.longPrefixes.TryAcquire(2))
		gate.longPrefixes.Release(2)
	})
}

func TestLongContextShortPrefixesBoundedWhileWaitingForOrdinarySlot(t *testing.T) {
	longContextFixture(t)
	gate := newLongContextGate()
	gate.shortPrefixes = semaphore.NewWeighted(1)
	router := longContextRouter(gate, func(c *gin.Context) {
		_, err := getModelFromJSONBody(c)
		assert.NoError(t, err)
		c.Status(http.StatusNoContent)
	})
	var release func()
	for range 2 {
		held, err := common.AcquireRelaySlot(t.Context(), 42)
		require.NoError(t, err)
		defer held()
		release = held
	}
	first := longContextRequest(t, 512, "unknown")
	probed := make(chan struct{})
	first.Body = &readCloser{Reader: first.Body, closeFn: func() error { close(probed); return nil }}
	done := make(chan int, 1)
	go func() { done <- serveLongContext(router, first).Code }()
	select {
	case <-probed:
	case <-time.After(3 * time.Second):
		t.Fatal("first prefix not read")
	}
	full := serveLongContext(router, longContextRequest(t, 512, "gzip"))
	assert.Equal(t, http.StatusServiceUnavailable, full.Code)
	assert.Contains(t, full.Body.String(), "long_context_queue_full")
	release()
	assert.Equal(t, http.StatusNoContent, <-done)
	assert.Equal(t, http.StatusNoContent, serveLongContext(router, longContextRequest(t, 512, "gzip")).Code)
}

func TestLongContextLateProbeCannotEnter(t *testing.T) {
	longContextFixture(t)
	synctest.Test(t, func(t *testing.T) {
		gate := newLongContextGate()
		router := longContextRouter(gate, func(c *gin.Context) { c.Status(http.StatusNoContent) })
		reader, writer := io.Pipe()
		req := longContextRequest(t, 512, "unknown")
		req.Body = reader
		done := make(chan *httptest.ResponseRecorder, 1)
		go func() { done <- serveLongContext(router, req) }()
		synctest.Wait()
		// Recorder 不提供网络读期限，模拟 Read 在等待期限后才返回 EOF。
		<-time.After(gate.wait + time.Second)
		require.NoError(t, writer.Close())
		result := <-done
		assert.Equal(t, http.StatusServiceUnavailable, result.Code)
		assert.Contains(t, result.Body.String(), "long_context_timeout")
		assert.Zero(t, common.GetAdmissionStats().Active)
	})
}

func TestLongContextZstdWindowLimits(t *testing.T) {
	longContextFixture(t)
	for _, tc := range []struct {
		name, budget string
		window       byte
		want         int
	}{
		{"within budget", "1", 0x50, http.StatusNoContent},
		{"over budget", "1", 0x58, http.StatusRequestEntityTooLarge},
		{"over probe cap", "128", 0x70, http.StatusRequestEntityTooLarge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("LONG_CONTEXT_BUDGET_MB", tc.budget)
			// 非单段帧，窗口依次为 1、2、16 MiB，实际只解出一个小 JSON。
			const payload = `{"model":"m"}`
			frame := []byte{0x28, 0xb5, 0x2f, 0xfd, 0, tc.window, byte(len(payload)<<3 | 1), 0, 0}
			req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(append(frame, payload...)))
			req.Header.Set("Content-Encoding", "zstd")
			req.Header.Set("Content-Type", gin.MIMEJSON)
			router := longContextRouter(newLongContextGate(), func(c *gin.Context) {
				model, err := getModelFromJSONBody(c)
				require.NoError(t, err)
				assert.Equal(t, "m", model.Model)
				c.Status(http.StatusNoContent)
			})
			assert.Equal(t, tc.want, serveLongContext(router, req).Code)
		})
	}
}

func TestLongContextReadDeadlineOnWire(t *testing.T) {
	longContextFixture(t)
	t.Setenv("LONG_CONTEXT_WAITING_ROOM", "0")
	gate := newLongContextGate()
	gate.wait = 200 * time.Millisecond
	server := httptest.NewServer(longContextRouter(gate, Distribute()))
	defer server.Close()
	for _, tc := range []struct {
		name, upload, code string
	}{
		{"incomplete probe", "Transfer-Encoding: chunked\r\n\r\n1000\r\na", "long_context_timeout"},
		{"after probe", "Transfer-Encoding: chunked\r\n\r\n1000\r\n" + strings.Repeat("a", 1024), "long_context_timeout"},
		{"known length", "Content-Length: 2048\r\n\r\na", "long_context_timeout"},
		{"expect", "Content-Length: 2048\r\nExpect: 100-continue\r\n\r\n", "long_context_queue_full"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name == "expect" {
				require.True(t, gate.requests.TryAcquire(2))
				defer gate.requests.Release(2)
			}
			conn, err := net.DialTimeout("tcp", server.Listener.Addr().String(), 3*time.Second)
			require.NoError(t, err)
			defer conn.Close()
			require.NoError(t, conn.SetDeadline(time.Now().Add(3*time.Second)))
			_, err = io.WriteString(conn, "POST /v1/chat/completions HTTP/1.1\r\nHost: localhost\r\nContent-Type: application/json\r\n"+tc.upload)
			require.NoError(t, err)
			resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
			require.NoError(t, err)
			defer resp.Body.Close()
			require.Equal(t, http.StatusServiceUnavailable, resp.StatusCode)
			assert.True(t, resp.Close)
			assert.Equal(t, "1", resp.Header.Get("Retry-After"))
			data, err := io.ReadAll(resp.Body)
			require.NoError(t, err)
			assert.Contains(t, string(data), tc.code)
			assert.Zero(t, common.GetAdmissionStats().Active)
			require.True(t, gate.bytes.TryAcquire(gate.budget))
			gate.bytes.Release(gate.budget)
		})
	}
}

func TestLongContextUnknownUsesDecodedSizeAndReplays(t *testing.T) {
	longContextFixture(t)
	t.Setenv("LONG_CONTEXT_WAITING_ROOM", "0")
	for _, encoding := range []string{"unknown", "chunked", "gzip", "br", "zstd"} {
		t.Run(encoding, func(t *testing.T) {
			var router *gin.Engine
			router = longContextRouter(newLongContextGate(), func(c *gin.Context) {
				model, err := getModelFromJSONBody(c)
				require.NoError(t, err)
				assert.Equal(t, "m", model.Model)
				_, heavy := c.Get(common.KeyLongContextCounter)
				require.True(t, heavy)
				if c.GetHeader("Outer") != "" {
					replayed, err := io.ReadAll(c.Request.Body)
					require.NoError(t, err)
					assert.Equal(t, longContextJSON(1024), string(replayed))
					tooBig := serveLongContext(router, longContextRequest(t, (1<<20)-1023, ""))
					assert.Equal(t, http.StatusServiceUnavailable, tooBig.Code)
					fits := serveLongContext(router, longContextRequest(t, (1<<20)-1024, ""))
					assert.Equal(t, http.StatusNoContent, fits.Code)
				}
				c.Status(http.StatusNoContent)
			})
			req := longContextRequest(t, 1024, encoding)
			req.Header.Set("Outer", "yes")
			assert.Equal(t, http.StatusNoContent, serveLongContext(router, req).Code)
			assert.Equal(t, http.StatusNoContent, serveLongContext(router, longContextRequest(t, 1<<20, "")).Code)
		})
	}
}

func TestLongContextBodyErrorsReturnReservations(t *testing.T) {
	longContextFixture(t)
	require.NoError(t, i18n.Init())
	t.Setenv("LONG_CONTEXT_WAITING_ROOM", "0")
	t.Setenv("LONG_CONTEXT_MAX_CONCURRENT", "1")
	router := longContextRouter(newLongContextGate(), func(c *gin.Context) {
		common.SetContextKey(c, constant.ContextKeyTokenSpecificChannelId, "invalid")
		Distribute()(c)
	})
	for _, encoding := range []string{"", "chunked", "gzip", "br", "zstd"} {
		w := serveLongContext(router, longContextRequest(t, 1<<20+1, encoding))
		assert.Equal(t, http.StatusRequestEntityTooLarge, w.Code, encoding)
		assert.Contains(t, w.Body.String(), "read_request_body_failed")
		assert.Empty(t, w.Header().Get("Retry-After"))
	}
	malformed := longContextRequest(t, 1024, "")
	malformed.Header.Set("Content-Encoding", "gzip")
	w := serveLongContext(router, malformed)
	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Empty(t, w.Body.String())
	for _, declared := range []int64{1, 1024, 1 << 62} {
		req := longContextRequest(t, 2048, "")
		req.ContentLength = declared
		assert.Equal(t, http.StatusRequestEntityTooLarge, serveLongContext(router, req).Code)
	}
	bad := longContextRequest(t, 1<<20, "")
	bad.Body = io.NopCloser(strings.NewReader(strings.Repeat("x", 1<<20)))
	assert.Equal(t, http.StatusBadRequest, serveLongContext(router, bad).Code)
	req := longContextRequest(t, 1<<20, "")
	assert.Equal(t, http.StatusBadRequest, serveLongContext(router, req).Code)
	assert.Zero(t, common.GetAdmissionStats().Active)
}

func TestLongContextAdmissionScopeAndSwitches(t *testing.T) {
	longContextFixture(t)
	marker := func(c *gin.Context) { c.Status(http.StatusNoContent) }
	router := longContextRouter(newLongContextGate(), marker)
	large := func() *http.Request {
		req := longContextRequest(t, 1024, "")
		req.ContentLength = 1<<20 + 1
		return req
	}
	for _, path := range []string{"/v1/chat/completions", "/v1/completions", "/v1/responses", "/v1/responses/compact"} {
		req := large()
		req.URL.Path = path
		assert.Equal(t, http.StatusRequestEntityTooLarge, serveLongContext(router, req).Code, path)
	}
	for _, path := range []string{"/pg/chat/completions", "/v1/messages", "/v1/images/edits"} {
		req := large()
		req.URL.Path = path
		assert.Equal(t, http.StatusNoContent, serveLongContext(router, req).Code, path)
	}
	req := large()
	req.Header.Set("Content-Type", gin.MIMEMultipartPOSTForm)
	assert.Equal(t, http.StatusNoContent, serveLongContext(router, req).Code)
	t.Setenv("LONG_CONTEXT_ADMISSION_ENABLED", "false")
	disabled := longContextRouter(newLongContextGate(), marker)
	assert.Equal(t, http.StatusNoContent, serveLongContext(disabled, large()).Code)
	for _, cfg := range []common.PerformanceMonitorConfig{{Enabled: true}, {AdmissionEnabled: true}} {
		common.SetPerformanceMonitorConfig(cfg)
		assert.Equal(t, http.StatusNoContent, serveLongContext(router, large()).Code)
	}
}
