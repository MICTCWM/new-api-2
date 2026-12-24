package middleware

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// Keep the old two-read path as a reference for both parity and cost.
func oldJSONRoute(c *gin.Context) (*ModelRequest, bool, error) {
	storage, err := common.GetBodyStorage(c)
	if err != nil {
		return nil, false, err
	}
	body, err := storage.Bytes()
	if err != nil {
		return nil, false, err
	}
	if !gjson.ValidBytes(body) {
		return nil, false, errors.New("invalid JSON request body")
	}
	values := gjson.GetManyBytes(body, "model", "group")
	model, err := getJSONStringValue(values[0], "model")
	if err != nil {
		return nil, false, err
	}
	group, err := getJSONStringValue(values[1], "group")
	if err != nil {
		return nil, false, err
	}
	if _, err := storage.Seek(0, io.SeekStart); err != nil {
		return nil, false, err
	}
	c.Request.Body = io.NopCloser(storage)
	return &ModelRequest{Model: model, Group: group}, requestUsesStream(c, nil), nil
}

func mergedJSONRoute(c *gin.Context) (*ModelRequest, bool, error) {
	req, err := getModelFromJSONBody(c)
	if err != nil {
		return nil, false, err
	}
	return req, requestUsesStream(c, req.jsonStream), nil
}

func routeContext(t testing.TB, path, body string, disk bool) *gin.Context {
	t.Helper()
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json; charset=utf-8")
	cfg := common.GetDiskCacheConfig()
	if disk {
		common.SetDiskCacheConfig(common.DiskCacheConfig{Enabled: true, MaxSizeMB: 16, Path: t.TempDir()})
	} else {
		common.SetDiskCacheConfig(common.DiskCacheConfig{})
	}
	storage, err := common.GetBodyStorage(c)
	common.SetDiskCacheConfig(cfg)
	require.NoError(t, err)
	t.Cleanup(func() { common.CleanupBodyStorage(c) })
	require.Equal(t, disk, storage.IsDisk())
	return c
}

func TestJSONRouteMatchesGJSON(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"first", `{"model":"first","model":2,"group":"a","group":"b","stream":false,"stream":true}`},
		{"first null", `{"model":null,"model":"x","group":null,"stream":null,"stream":1}`},
		{"escaped keys", `{"mo\u0064el":"first","model":"last","gr\u006fup":"g","strea\u006d":true}`},
		{"escaped values", `{"model":"a\"b\/c","group":"\ud83d\ude00","stream":"Tr\u0055e"}`},
		{"nested", `{"Model":"wrong","messages":[{"model":1,"stream":true,"group":{}}],"stream":0}`},
		{"string", `{"stream":"1"}`},
		{"number", `{"stream":-1.4e-2}`},
		{"overflow", `{"stream":1e999}`},
		{"array", `{"stream":[true]}`},
		{"object", `{"stream":{"stream":true}}`},
		{"non-object root", `[{"model":"hidden","stream":true}]`},
		{"group error", `{"model":"m","group":false}`},
		{"model error first", `{"group":[],"model":{}}`},
		{"syntax before types", `{"model":false,"messages":[1,]}`},
		{"bad skipped escape", `{"model":"m","stream":true,"messages":["\q"]}`},
		{"trailing data", `{"model":"m","stream":true} {}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := routeContext(t, "/v1/chat/completions", tc.body+strings.Repeat(" ", 8192), false)
			want, wantStream, wantErr := oldJSONRoute(c)
			got, stream, err := mergedJSONRoute(c)
			if wantErr != nil {
				require.EqualError(t, err, wantErr.Error())
				assert.Nil(t, got)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, want.Model, got.Model)
			assert.Equal(t, want.Group, got.Group)
			assert.Equal(t, wantStream, stream)
		})
	}
}

type routeStorage struct {
	common.BodyStorage
	reads int
}

func (s *routeStorage) Bytes() ([]byte, error) {
	s.reads++
	return s.BodyStorage.Bytes()
}

func TestDistributeJSONRouteReadsOnceAndReplays(t *testing.T) {
	require.NoError(t, i18n.Init())
	for _, tc := range []struct {
		path         string
		disk, stream bool
	}{
		{"/v1/chat/completions", false, false},
		{"/pg/chat/completions", true, true},
		{"/v1/audio/translations", true, false},
	} {
		t.Run(tc.path, func(t *testing.T) {
			body := `{"messages":[{"content":"` + strings.Repeat(" hello", 2000) + `"}],"model":"m","group":"g"`
			if tc.stream {
				body += `,"stream":true`
			}
			body += "}"
			c := routeContext(t, tc.path, body, tc.disk)
			storage, err := common.GetBodyStorage(c)
			require.NoError(t, err)
			counted := &routeStorage{BodyStorage: storage}
			c.Set(common.KeyBodyStorage, counted)
			common.SetContextKey(c, constant.ContextKeyIsStream, !tc.stream)
			// Stop at channel selection without a database lookup.
			common.SetContextKey(c, constant.ContextKeyTokenSpecificChannelId, "invalid")
			Distribute()(c)
			require.Equal(t, http.StatusBadRequest, c.Writer.Status())
			assert.Equal(t, tc.stream, common.GetContextKeyBool(c, constant.ContextKeyIsStream))
			assert.Equal(t, 1, counted.reads)
			replay, err := io.ReadAll(c.Request.Body)
			require.NoError(t, err)
			assert.Equal(t, body, string(replay))
		})
	}
}

func TestRequestStreamScopeAndFallback(t *testing.T) {
	c := routeContext(t, "/v1/chat/completions", `{"model":"m","stream":true}`, false)
	first, _, err := getModelRequest(c)
	require.NoError(t, err)
	require.True(t, requestUsesStream(c, first.jsonStream))
	for _, tc := range []struct {
		path, contentType, body, model string
		stream                         bool
	}{
		{"/v1/chat/completions", gin.MIMEJSON, `{"model":"next","stream":false}`, "next", false},
		{"/v1/chat/completions", gin.MIMEPOSTForm, `model=form&stream=true`, "form", false},
		{"/v1/chat/completions", "", `{"stream":"true"}`, "", true},
		{"/v1beta/models/g:generateContent", gin.MIMEJSON, `{"model":1,"stream":1}`, "g", true},
		{"/v1beta/models/g:streamGenerateContent", gin.MIMEJSON, `invalid`, "g", true},
		{"/v1/chat/streamGenerateContent", gin.MIMEJSON, `{"model":"m","stream":false}`, "m", true},
	} {
		common.CleanupBodyStorage(c)
		c.Request = httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
		c.Request.Header.Set("Content-Type", tc.contentType)
		req, _, err := getModelRequest(c)
		require.NoError(t, err, tc.path)
		assert.Equal(t, tc.model, req.Model, tc.path)
		assert.Equal(t, tc.stream, requestUsesStream(c, req.jsonStream), tc.path)
	}
}

func BenchmarkJSONRequestRoute720k(b *testing.B) {
	body := `{"model":"gpt-4o-mini","messages":[{"role":"user","content":"` + strings.Repeat(" hello", 120000) + `"}],"group":"vip","stream":true}`
	for _, storage := range []string{"Memory", "Disk"} {
		for _, tc := range []struct {
			name  string
			route func(*gin.Context) (*ModelRequest, bool, error)
		}{{"Old", oldJSONRoute}, {"Merged", mergedJSONRoute}} {
			b.Run(storage+"/"+tc.name, func(b *testing.B) {
				c := routeContext(b, "/v1/chat/completions", body, storage == "Disk")
				b.SetBytes(int64(len(body)))
				b.ReportAllocs()
				var req *ModelRequest
				var stream bool
				var err error
				for b.Loop() {
					req, stream, err = tc.route(c)
				}
				require.NoError(b, err)
				assert.Equal(b, "gpt-4o-mini", req.Model)
				assert.Equal(b, "vip", req.Group)
				assert.True(b, stream)
			})
		}
	}
}
