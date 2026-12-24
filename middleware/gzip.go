package middleware

import (
	"compress/gzip"
	"io"
	"net/http"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/andybalholm/brotli"
	"github.com/gin-gonic/gin"
	"github.com/klauspost/compress/zstd"
)

type readCloser struct {
	io.Reader
	closeFn func() error
}

func (rc *readCloser) Close() error {
	return rc.closeFn()
}

func relayBodyLimit() int64 {
	maxMB := constant.MaxRequestBodyMB
	if maxMB <= 0 {
		maxMB = 32
	}
	return int64(maxMB) << 20
}

// 探测时尚未预留正文字节，限制单个 zstd 解压器的窗口（含单段帧）。
const maxProbeZstdWindow = 8 << 20

func decodeBody(body io.ReadCloser, encoding string, budget int64) (io.ReadCloser, error) {
	switch encoding {
	case "gzip":
		reader, err := gzip.NewReader(body)
		if err != nil {
			return nil, err
		}
		return &readCloser{Reader: reader, closeFn: func() error {
			_ = reader.Close()
			return body.Close()
		}}, nil
	case "br":
		return &readCloser{Reader: brotli.NewReader(body), closeFn: body.Close}, nil
	case "zstd":
		var opts []zstd.DOption
		if budget > 0 {
			window := uint64(min(budget, maxProbeZstdWindow))
			opts = []zstd.DOption{
				zstd.WithDecoderConcurrency(1), zstd.WithDecodeBuffersBelow(0),
				zstd.WithDecoderMaxMemory(window), zstd.WithDecoderMaxWindow(window),
			}
		}
		reader, err := zstd.NewReader(body, opts...)
		if err != nil {
			return nil, err
		}
		return &readCloser{Reader: reader, closeFn: func() error {
			reader.Close()
			return body.Close()
		}}, nil
	}
	return body, nil
}

// gzip.NewReader 也会读取请求头部；等到鉴权通过、拿到探测槽后再创建解压器。
type deferredDecoder struct {
	io.ReadCloser
	encoding string
	budget   int64
}

func (d *deferredDecoder) Read(p []byte) (int, error) {
	if d.encoding != "" {
		body, err := decodeBody(d.ReadCloser, d.encoding, d.budget)
		if err != nil {
			return 0, errDecoderInit
		}
		d.ReadCloser, d.encoding = body, ""
	}
	return d.ReadCloser.Read(p)
}

func DecompressRequestMiddleware() gin.HandlerFunc {
	return decompressRequestMiddleware(instanceLongContextGate())
}

func decompressRequestMiddleware(gate *longContextGate) gin.HandlerFunc {
	return func(c *gin.Context) {
		body := c.Request.Body
		if body == nil || c.Request.Method == http.MethodGet {
			c.Next()
			return
		}
		encoding := c.GetHeader("Content-Encoding")
		switch encoding {
		case "gzip", "br", "zstd":
			cfg := common.GetPerformanceMonitorConfig()
			if gate != nil && cfg.Enabled && cfg.AdmissionEnabled && isOpenAIContextJSON(c) {
				body = &deferredDecoder{ReadCloser: body, encoding: encoding, budget: min(gate.budget, relayBodyLimit())}
				// Content-Length 只描述压缩数据，不能用于准入或正文预分配。
				c.Request.ContentLength = -1
				c.Request.Header.Del("Content-Length")
			} else {
				decoded, err := decodeBody(body, encoding, 0)
				if err != nil {
					_ = body.Close()
					c.AbortWithStatus(http.StatusBadRequest)
					return
				}
				body = decoded
			}
			c.Request.Header.Del("Content-Encoding")
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, body, relayBodyLimit())
		c.Next()
	}
}
