// Copyright (C) 2023-2026 QuantumNous
// SPDX-License-Identifier: AGPL-3.0-or-later

package helper

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Intentionally inherit WriteString: middleware that only intercepts Write
// must see every byte sent to the client.
type sseCaptureWriter struct {
	gin.ResponseWriter
	pending  strings.Builder
	flushed  []string
	writeErr error
}

func (w *sseCaptureWriter) Write(p []byte) (int, error) {
	if w.writeErr != nil {
		return 0, w.writeErr
	}
	w.pending.Write(p)
	return w.ResponseWriter.Write(p)
}

func (w *sseCaptureWriter) Flush() {
	w.flushed = append(w.flushed, w.pending.String())
	w.pending.Reset()
	w.ResponseWriter.Flush()
}

func newSSEContext() (*gin.Context, *httptest.ResponseRecorder, *sseCaptureWriter) {
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	writer := &sseCaptureWriter{ResponseWriter: c.Writer}
	c.Writer = writer
	return c, recorder, writer
}

func TestStringDataWireFormat(t *testing.T) {
	c, recorder, writer := newSSEContext()
	c.Status(http.StatusAccepted)
	c.Header("Cache-Control", "private")
	require.NoError(t, StringDataImmediate(c, ""))
	require.NoError(t, StringData(c, "中\r\nline\r\r\n"))

	want := []string{"data: \n\n", "data: 中\\r\nline\\r\\r\n\n\n"}
	assert.Equal(t, want, writer.flushed)
	assert.Equal(t, strings.Join(want, ""), recorder.Body.String())
	assert.Equal(t, http.StatusAccepted, recorder.Code)
	assert.Equal(t, "text/event-stream", recorder.Result().Header.Get("Content-Type"))
	assert.Equal(t, "private", recorder.Result().Header.Get("Cache-Control"))
}

func TestStringDataImmediateAndBufferedNamedFrames(t *testing.T) {
	setting := operation_setting.GetResponseRewriteSetting()
	original := *setting
	t.Cleanup(func() { *setting = original })
	*setting = operation_setting.ResponseRewriteSetting{
		TextEnabled: true,
		TextRules:   []operation_setting.ResponseRewriteRule{{Find: "abcdef", Replace: "X"}},
	}
	c, recorder, writer := newSSEContext()
	service.InstallResponseRewriter(c, &relaycommon.RelayInfo{RelayFormat: types.RelayFormatClaude})
	const delta = `{"type":"content_block_delta","delta":{"type":"text_delta","text":"abc"}}`
	const held = `{"type":"content_block_delta","delta":{"type":"text_delta","text":""}}`
	const stop = `{"type":"message_stop"}`
	require.NoError(t, StringDataImmediate(c, delta))
	require.NoError(t, StringData(c, delta))
	require.NoError(t, StringData(c, stop))

	const prefix = "event: content_block_delta\ndata: "
	want := []string{
		prefix + delta + "\n\n",
		prefix + held + "\n\n",
		prefix + delta + "\n\nevent: message_stop\ndata: " + stop + "\n\n",
	}
	assert.Equal(t, want, writer.flushed)
	assert.Equal(t, strings.Join(want, ""), recorder.Body.String())
	assert.Equal(t, "no-cache", recorder.Result().Header.Get("Cache-Control"))
}

func TestStringDataWriteErrorAndCancellation(t *testing.T) {
	c, recorder, writer := newSSEContext()
	ctx, cancel := context.WithCancel(c.Request.Context())
	defer cancel()
	c.Request = c.Request.WithContext(ctx)
	writer.writeErr = io.ErrClosedPipe
	require.NoError(t, StringData(c, "first"))
	assert.False(t, c.IsAborted())
	assert.Empty(t, c.Errors)
	assert.True(t, recorder.Flushed)

	writer.writeErr = nil
	cancel()
	require.ErrorIs(t, StringData(c, "late"), context.Canceled)
	require.ErrorIs(t, StringDataImmediate(c, "late"), context.Canceled)
	assert.Empty(t, recorder.Body.String())
	assert.Len(t, writer.flushed, 1)
}
