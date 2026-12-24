package middleware

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
	"github.com/klauspost/compress/zstd"
	"golang.org/x/sync/semaphore"
)

const longContextKey = "long_context_reservation"

var (
	instanceLongContextGate = sync.OnceValue(newLongContextGate)
	errLongContextFull      = errors.New("long context admission queue is full; please retry")
	errDecoderInit          = errors.New("invalid compressed request header")
)

func isOpenAIContextJSON(c *gin.Context) bool {
	if c.Request.Method != http.MethodPost || !strings.HasPrefix(c.GetHeader("Content-Type"), gin.MIMEJSON) {
		return false
	}
	switch c.Request.URL.Path {
	case "/v1/chat/completions", "/v1/completions", "/v1/responses", "/v1/responses/compact":
		return true
	}
	return false
}

type longContextGate struct {
	threshold, budget           int64 // 解压后原文字节，不含 JSON 解码等工作内存
	wait                        time.Duration
	probes, requests            *semaphore.Weighted
	longPrefixes, shortPrefixes *semaphore.Weighted
	bytes, waiting              *semaphore.Weighted
	counter                     *common.LongContextCounter
}

func newLongContextGate() *longContextGate {
	if !common.GetEnvOrDefaultBool("LONG_CONTEXT_ADMISSION_ENABLED", true) {
		return nil
	}
	limit := func(key string, fallback, low, high int) int64 {
		return int64(min(high, max(low, common.GetEnvOrDefault("LONG_CONTEXT_"+key, fallback))))
	}
	budget := limit("BUDGET_MB", 128, 1, 16384) << 20
	wait := time.Duration(limit("WAIT_SECONDS", 45, 1, 300)) * time.Second
	return &longContextGate{
		threshold:     limit("THRESHOLD_KB", 256, 1, 1024) << 10,
		budget:        budget,
		wait:          wait,
		probes:        semaphore.NewWeighted(2),
		longPrefixes:  semaphore.NewWeighted(4),
		shortPrefixes: semaphore.NewWeighted(32),
		requests:      semaphore.NewWeighted(limit("MAX_CONCURRENT", 32, 1, 1024)),
		bytes:         semaphore.NewWeighted(budget),
		waiting:       semaphore.NewWeighted(limit("WAITING_ROOM", 512, 0, 8192)),
		counter:       common.NewLongContextCounter(limit("COUNT_CONCURRENT", 1, 1, 64), wait),
	}
}

func (g *longContextGate) acquire(ctx context.Context, pool *semaphore.Weighted, n int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if pool.TryAcquire(n) {
		return nil
	}
	if !g.waiting.TryAcquire(1) {
		return errLongContextFull
	}
	defer g.waiting.Release(1)
	return pool.Acquire(ctx, n)
}

type longContextReservation struct {
	gate         *longContextGate
	size         int64
	prefix       *semaphore.Weighted
	releaseRelay func()
	body         io.ReadCloser
	deadline     time.Time
}

func (r *longContextReservation) releasePrefix() {
	if r.prefix != nil {
		r.prefix.Release(1)
		r.prefix = nil
	}
}

func (r *longContextReservation) releaseHeavy() {
	if r.size > 0 {
		r.gate.bytes.Release(r.size)
		r.gate.requests.Release(1)
		r.size = 0
	}
}

func (r *longContextReservation) release(c *gin.Context) {
	if r.releaseRelay != nil {
		r.releaseRelay()
		r.releaseRelay = nil
	}
	r.releaseHeavy()
	r.releasePrefix()
	if r.body != nil {
		// HTTP/1 在 Close 和写响应时都可能尝试排空未读正文，尤其是 Expect: 100-continue。
		if c.Request.ProtoMajor == 1 && !c.Writer.Written() {
			c.Header("Connection", "close")
		}
		_ = http.NewResponseController(c.Writer).SetReadDeadline(time.Now())
		_ = r.body.Close()
		r.body = nil
		c.Request.Body = http.NoBody
	}
}

// net/http 的读超时也会取消请求上下文，必须先识别读期限，再判断客户端断开。
func (r *longContextReservation) readError(ctx context.Context, err error) error {
	if errors.Is(err, os.ErrDeadlineExceeded) || (!r.deadline.IsZero() && !time.Now().Before(r.deadline)) {
		return common.ErrLongContextTimeout
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if longContextTooLarge(err) {
		return common.ErrRequestBodyTooLarge
	}
	return err
}

func (r *longContextReservation) probe(wait context.Context) ([]byte, error) {
	g := r.gate
	if err := g.acquire(wait, g.probes, 1); err != nil {
		return nil, err
	}
	defer g.probes.Release(1)
	prefix, err := io.ReadAll(io.LimitReader(r.body, g.threshold))
	if err = r.readError(wait, err); err != nil {
		return nil, err
	}
	// 探测完成后换成独立驻留额度，排队的长请求不能占住短请求的探测槽。
	pool := g.longPrefixes
	if int64(len(prefix)) < g.threshold {
		pool = g.shortPrefixes
	}
	if !pool.TryAcquire(1) {
		return nil, errLongContextFull
	}
	r.prefix = pool
	return prefix, nil
}

func (r *longContextReservation) admit(c *gin.Context) error {
	g, req := r.gate, c.Request
	size := req.ContentLength
	if len(req.TransferEncoding) != 0 {
		size = -1
	}
	limit := min(g.budget, relayBodyLimit())
	if size > limit {
		return common.ErrRequestBodyTooLarge
	}
	wait := req.Context()
	if size <= 0 || size >= g.threshold {
		var cancel context.CancelFunc
		wait, cancel = context.WithTimeout(wait, g.wait)
		defer cancel()
		r.deadline, _ = wait.Deadline()
	}
	var reader io.Reader = r.body
	if size <= 0 {
		_ = http.NewResponseController(c.Writer).SetReadDeadline(r.deadline)
		prefix, err := r.probe(wait)
		if err != nil {
			return err
		}
		size = int64(len(prefix))
		reader = bytes.NewReader(prefix)
		if size < g.threshold {
			if err := r.finishUpload(c); err != nil {
				return err
			}
			req.ContentLength = size
		} else {
			reader = io.MultiReader(reader, r.body)
			req.ContentLength = -1
			size = limit
		}
	}
	// Close 由准入层负责，出错时必须先释放额度，再终止未读正文。
	req.Body = http.MaxBytesReader(c.Writer, io.NopCloser(reader), size)
	if size >= g.threshold {
		if err := g.acquire(wait, g.requests, 1); err != nil {
			return err
		}
		if err := g.acquire(wait, g.bytes, size); err != nil {
			g.requests.Release(1)
			return err
		}
		r.size = size
	}
	var err error
	r.releaseRelay, err = common.AcquireRelaySlot(wait, c.GetInt("id"))
	if err != nil {
		return err
	}
	if r.deadline.IsZero() {
		// 已知短请求沿用普通队列，只限制拿到槽后的上传时间。
		r.deadline = time.Now().Add(g.wait)
	}
	if err := r.readError(wait, nil); err != nil {
		return err
	}
	if r.body != nil {
		_ = http.NewResponseController(c.Writer).SetReadDeadline(r.deadline)
	}
	return nil
}

func (r *longContextReservation) finishUpload(c *gin.Context) error {
	if r.body == nil {
		return nil
	}
	err := r.body.Close()
	r.body = nil
	if err = r.readError(c.Request.Context(), err); err != nil {
		if c.Request.ProtoMajor == 1 {
			c.Header("Connection", "close")
		}
		return err
	}
	_ = http.NewResponseController(c.Writer).SetReadDeadline(time.Time{})
	return nil
}

func (r *longContextReservation) onBodyRead(c *gin.Context, storage common.BodyStorage, err error) error {
	if err = r.readError(c.Request.Context(), err); err == nil {
		err = r.finishUpload(c)
	}
	if err != nil {
		r.release(c)
		return err
	}
	r.releasePrefix()
	actual := storage.Size()
	if actual < r.gate.threshold {
		r.releaseHeavy()
		return nil
	}
	if r.size > actual {
		r.gate.bytes.Release(r.size - actual)
		r.size = actual
	}
	c.Set(common.KeyLongContextCounter, r.gate.counter)
	return nil
}

func longContextTooLarge(err error) bool {
	return common.IsRequestBodyTooLargeError(err) || errors.Is(err, zstd.ErrDecoderSizeExceeded) || errors.Is(err, zstd.ErrWindowSizeExceeded)
}

func isLongContextReadError(err error) bool {
	return err == common.ErrRequestBodyTooLarge || err == common.ErrLongContextTimeout || err == context.Canceled || err == context.DeadlineExceeded
}

func abortLongContext(c *gin.Context, err error) {
	switch {
	case errors.Is(err, context.Canceled):
		c.Status(499)
		c.Abort()
	case errors.Is(err, errDecoderInit):
		c.AbortWithStatus(http.StatusBadRequest)
	case longContextTooLarge(err):
		writeSystemOverload(c, types.NewErrorWithStatusCode(common.ErrRequestBodyTooLarge, types.ErrorCodeReadRequestBodyFailed, http.StatusRequestEntityTooLarge))
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, common.ErrLongContextTimeout), errors.Is(err, errLongContextFull):
		code := types.ErrorCode("long_context_queue_full")
		if err != errLongContextFull {
			err, code = common.ErrLongContextTimeout, "long_context_timeout"
		}
		c.Header("Retry-After", "1")
		writeSystemOverload(c, types.NewErrorWithStatusCode(err, code, http.StatusServiceUnavailable))
	default:
		abortWithOpenAiMessage(c, http.StatusBadRequest, i18n.T(c, i18n.MsgDistributorInvalidRequest, map[string]any{"Error": err.Error()}))
	}
}
