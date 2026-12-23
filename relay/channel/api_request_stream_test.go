package channel

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDoApiRequestStreamDisconnectBeforeHeaders(t *testing.T) {
	guard, stop := context.WithTimeout(context.Background(), 5*time.Second)
	waiting := make(chan string, 1)
	released := make(chan error, 1)
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if attempts.Add(1) != 1 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		// Read the POST through EOF so HTTP/1 can detect the client closing.
		_, _ = io.Copy(io.Discard, r.Body)
		waiting <- r.Header.Get("Content-Encoding")
		select {
		case <-r.Context().Done():
			released <- r.Context().Err()
		case <-guard.Done():
		}
	}))
	defer server.Close()
	defer stop()

	c := newGzipTestContext(t, "application/json")
	downstream, disconnect := context.WithCancel(c.Request.Context())
	defer disconnect()
	c.Request = c.Request.WithContext(downstream)
	info := &relaycommon.RelayInfo{IsStream: true, DisablePing: true, ChannelMeta: &relaycommon.ChannelMeta{}}
	info.ChannelSetting.GzipEnabled = true
	var resp *http.Response
	var err error
	done := make(chan struct{})
	go func() {
		resp, err = DoApiRequest(&gzipTestAdaptor{baseURL: server.URL}, c, info, bytes.NewReader(gzipTestPayload()))
		close(done)
	}()
	select {
	case encoding := <-waiting:
		assert.Equal(t, "gzip", encoding)
	case <-guard.Done():
		require.FailNow(t, "upstream never received the request")
	}
	disconnect()
	select {
	case <-done:
	case <-guard.Done():
		require.FailNow(t, "relay kept waiting for response headers after disconnect")
	}
	select {
	case upstreamErr := <-released:
		assert.ErrorIs(t, upstreamErr, context.Canceled)
	case <-guard.Done():
		require.FailNow(t, "upstream request was not released")
	}
	require.Nil(t, resp)
	require.ErrorIs(t, err, context.Canceled)
	assert.EqualValues(t, 1, attempts.Load(), "disconnect must suppress the uncompressed replay")
	// TextHelper wraps the adaptor error before the controller checks its code.
	apiErr := types.NewOpenAIError(err, types.ErrorCodeDoRequestFailed, http.StatusInternalServerError)
	assert.True(t, types.IsClientCanceledError(apiErr))
	assert.Equal(t, 499, apiErr.StatusCode)
	assert.NotErrorIs(t, apiErr, ErrClientCanceledBeforeUpstream)
	assert.True(t, types.IsSkipRetryError(apiErr))
	assert.False(t, types.IsRecordErrorLog(apiErr))
}

type streamTestBody struct {
	*strings.Reader
	closed  bool
	onClose func()
}

func (b *streamTestBody) Close() error {
	b.closed = true
	if b.onClose != nil {
		b.onClose()
	}
	return nil
}

func TestDoApiRequestStreamAlreadyDisconnected(t *testing.T) {
	c := newTimeoutTestContext(t)
	downstream, disconnect := context.WithCancel(c.Request.Context())
	disconnect()
	c.Request = c.Request.WithContext(downstream)
	info := &relaycommon.RelayInfo{IsStream: true, ChannelMeta: &relaycommon.ChannelMeta{}}
	body := &streamTestBody{Reader: strings.NewReader("{}")}
	marked := false
	resp, err := DoApiRequest(&markerTestAdaptor{marked: &marked}, c, info, body)
	require.Nil(t, resp)
	require.ErrorIs(t, err, context.Canceled)
	var apiErr *types.NewAPIError
	require.ErrorAs(t, err, &apiErr)
	assert.True(t, types.IsClientCanceledError(apiErr))
	assert.ErrorIs(t, apiErr, ErrClientCanceledBeforeUpstream)
	assert.False(t, marked)
	assert.True(t, body.closed)
}

type streamGzipTestAdaptor struct {
	gzipTestAdaptor
	preparations int
	cancelReplay context.CancelFunc
}

func (a *streamGzipTestAdaptor) GetRequestURL(info *relaycommon.RelayInfo) (string, error) {
	a.preparations++
	if a.preparations == 2 && a.cancelReplay != nil {
		a.cancelReplay()
	}
	return a.gzipTestAdaptor.GetRequestURL(info)
}

func TestDoApiRequestStreamGzipRejectionWithoutBody(t *testing.T) {
	for _, tc := range []struct {
		name            string
		cancelAtHeaders bool
		cancelReplay    bool
	}{
		{name: "disconnect after headers", cancelAtHeaders: true},
		{name: "disconnect while preparing replay", cancelReplay: true},
		{name: "live client receives replay body"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			guard, stop := context.WithTimeout(context.Background(), 5*time.Second)
			released := make(chan struct{})
			var attempts atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				if attempts.Add(1) != 1 {
					assert.Empty(t, r.Header.Get("Content-Encoding"))
					_, _ = io.WriteString(w, "data: replay\n\n")
					return
				}
				assert.Equal(t, "gzip", r.Header.Get("Content-Encoding"))
				w.WriteHeader(http.StatusUnsupportedMediaType)
				w.(http.Flusher).Flush()
				select {
				case <-r.Context().Done():
					close(released)
				case <-guard.Done():
				}
			}))
			defer server.Close()
			defer stop()

			c := newGzipTestContext(t, "application/json")
			downstream, disconnect := context.WithCancel(c.Request.Context())
			defer disconnect()
			c.Request = c.Request.WithContext(downstream)
			adaptor := &streamGzipTestAdaptor{gzipTestAdaptor: gzipTestAdaptor{baseURL: server.URL}}
			if tc.cancelAtHeaders {
				// The relay closes the inbound body after handing off the headers,
				// before deciding whether the 415 should be replayed.
				c.Request.Body = &streamTestBody{Reader: strings.NewReader("{}"), onClose: disconnect}
			}
			if tc.cancelReplay {
				adaptor.cancelReplay = disconnect
			}
			info := &relaycommon.RelayInfo{IsStream: true, DisablePing: true, UpstreamContext: guard, ChannelMeta: &relaycommon.ChannelMeta{}}
			info.ChannelSetting.GzipEnabled = true
			resp, err := DoApiRequest(adaptor, c, info, bytes.NewReader(gzipTestPayload()))
			if resp != nil {
				defer resp.Body.Close()
			}
			require.NoError(t, guard.Err(), "relay waited for the 415 body")
			select {
			case <-released:
			case <-guard.Done():
				require.FailNow(t, "rejected gzip request stayed open")
			}
			if tc.cancelAtHeaders || tc.cancelReplay {
				require.Nil(t, resp)
				require.ErrorIs(t, err, context.Canceled)
				apiErr := types.NewOpenAIError(err, types.ErrorCodeDoRequestFailed, http.StatusInternalServerError)
				assert.True(t, types.IsClientCanceledError(apiErr))
				assert.Equal(t, 499, apiErr.StatusCode)
				assert.NotErrorIs(t, apiErr, ErrClientCanceledBeforeUpstream)
				assert.EqualValues(t, 1, attempts.Load())
				return
			}
			require.NoError(t, err)
			require.NotNil(t, resp)
			data, readErr := io.ReadAll(resp.Body)
			require.NoError(t, readErr)
			assert.Equal(t, "data: replay\n\n", string(data))
			assert.EqualValues(t, 2, attempts.Load())
		})
	}
}

type streamTestTransport func(*http.Request) (*http.Response, error)

func (f streamTestTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestDoRequestStreamDisconnectRacingWithHeaders(t *testing.T) {
	c := newTimeoutTestContext(t)
	downstream, disconnect := context.WithCancel(c.Request.Context())
	defer disconnect()
	c.Request = c.Request.WithContext(downstream)
	info := &relaycommon.RelayInfo{IsStream: true, DisablePing: true, ChannelMeta: &relaycommon.ChannelMeta{}}
	req, err := http.NewRequest(http.MethodGet, "http://upstream.test", nil)
	require.NoError(t, err)
	const data = "data: must not be read\n\n"
	body := &streamTestBody{Reader: strings.NewReader(data)}
	var upstream context.Context
	client := &http.Client{Transport: streamTestTransport(func(r *http.Request) (*http.Response, error) {
		upstream = r.Context()
		disconnect()
		return &http.Response{StatusCode: http.StatusOK, Body: body}, nil
	})}
	var attempt upstreamAttempt
	resp, err := attempt.doRequestWithClient(c, req, info, client)
	require.Nil(t, resp)
	require.ErrorIs(t, err, context.Canceled)
	assert.ErrorIs(t, upstream.Err(), context.Canceled)
	assert.True(t, body.closed)
	assert.Equal(t, len(data), body.Len(), "do not drain a canceled SSE response")
}

func TestDoRequestStreamBodyOutlivesHeaderWait(t *testing.T) {
	const data = "data: delayed\n\n"
	send := make(chan struct{})
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.(http.Flusher).Flush()
		select {
		case <-send:
			_, _ = io.WriteString(w, data)
		case <-r.Context().Done():
		}
	}))
	server.EnableHTTP2 = true
	server.StartTLS()
	defer server.Close()

	c := newTimeoutTestContext(t)
	downstream, disconnect := context.WithCancel(c.Request.Context())
	defer disconnect()
	c.Request = c.Request.WithContext(downstream)
	info := &relaycommon.RelayInfo{IsStream: true, DisablePing: true, ChannelMeta: &relaycommon.ChannelMeta{}}
	type traceKey struct{}
	parent, cancel := context.WithTimeout(context.WithValue(context.Background(), traceKey{}, "trace"), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(parent, http.MethodGet, server.URL, nil)
	require.NoError(t, err)
	var attempt upstreamAttempt
	resp, err := attempt.doRequestWithClient(c, req, info, server.Client())
	require.NoError(t, err)
	assert.Equal(t, 2, resp.ProtoMajor)
	upstream := resp.Request.Context()
	deadline, ok := upstream.Deadline()
	require.True(t, ok)
	wantDeadline, _ := parent.Deadline()
	assert.Equal(t, wantDeadline, deadline)
	assert.Equal(t, "trace", upstream.Value(traceKey{}))

	disconnect()
	close(send)
	body, readErr := io.ReadAll(resp.Body)
	assert.NoError(t, upstream.Err())
	require.NoError(t, resp.Body.Close())
	require.NoError(t, readErr)
	assert.Equal(t, data, string(body))
	assert.ErrorIs(t, upstream.Err(), context.Canceled)
	assert.NoError(t, parent.Err())
}

func TestDoRequestStreamUpstreamDeadlineIsNotClientDisconnect(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newTimeoutTestContext(t)
		info := &relaycommon.RelayInfo{IsStream: true, DisablePing: true, ChannelMeta: &relaycommon.ChannelMeta{}}
		parent, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(parent, http.MethodGet, "http://upstream.test", nil)
		require.NoError(t, err)
		client := &http.Client{Transport: streamTestTransport(func(r *http.Request) (*http.Response, error) {
			<-r.Context().Done()
			return nil, r.Context().Err()
		})}
		var attempt upstreamAttempt
		resp, err := attempt.doRequestWithClient(c, req, info, client)
		require.Nil(t, resp)
		require.ErrorIs(t, err, context.DeadlineExceeded)
		var apiErr *types.NewAPIError
		require.ErrorAs(t, err, &apiErr)
		assert.False(t, types.IsClientCanceledError(apiErr))
		assert.Equal(t, types.ErrorCodeDoRequestFailed, apiErr.GetErrorCode())
		assert.NoError(t, c.Request.Context().Err())
	})
}

func TestDoRequestStreamTransportFailureReleasesContext(t *testing.T) {
	c := newTimeoutTestContext(t)
	info := &relaycommon.RelayInfo{IsStream: true, DisablePing: true, ChannelMeta: &relaycommon.ChannelMeta{}}
	req, err := http.NewRequest(http.MethodGet, "http://upstream.test", nil)
	require.NoError(t, err)
	var upstream context.Context
	client := &http.Client{Transport: streamTestTransport(func(r *http.Request) (*http.Response, error) {
		upstream = r.Context()
		return nil, io.ErrUnexpectedEOF
	})}
	var attempt upstreamAttempt
	resp, err := attempt.doRequestWithClient(c, req, info, client)
	require.Nil(t, resp)
	var apiErr *types.NewAPIError
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, types.ErrorCodeDoRequestFailed, apiErr.GetErrorCode())
	assert.ErrorIs(t, upstream.Err(), context.Canceled)
	assert.NoError(t, req.Context().Err())
}

func TestDoApiRequestNonStreamIgnoresClientDisconnect(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "complete")
	}))
	defer server.Close()
	c := newTimeoutTestContext(t)
	downstream, disconnect := context.WithCancel(c.Request.Context())
	disconnect()
	c.Request = c.Request.WithContext(downstream)
	parent, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	info := &relaycommon.RelayInfo{UpstreamContext: parent, ChannelMeta: &relaycommon.ChannelMeta{}}
	resp, err := DoApiRequest(&timeoutTestAdaptor{baseURL: server.URL}, c, info, strings.NewReader("{}"))
	require.NoError(t, err)
	body, readErr := io.ReadAll(resp.Body)
	require.NoError(t, resp.Body.Close())
	require.NoError(t, readErr)
	assert.Equal(t, "complete", string(body))
	assert.NoError(t, parent.Err())
}
