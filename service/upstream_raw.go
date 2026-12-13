package service

import (
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/setting/operation_setting"
)

const (
	defaultRawBodyLimit = 65536
	maxRawBodyLimit     = 1024 * 1024
)

// BuildUpstreamRawSnapshot keeps the upstream error material verbatim (body is
// only truncated by the configured byte limit). The snapshot is admin-only and
// must never be serialized to clients.
func BuildUpstreamRawSnapshot(resp *http.Response, body []byte, retryAfter string) *types.UpstreamRawSnapshot {
	if resp == nil {
		return nil
	}
	limit := defaultRawBodyLimit
	if setting := operation_setting.GetFingerprintSanitizeSetting(); setting != nil && setting.RawBodyLimit > 0 {
		limit = setting.RawBodyLimit
	}
	if limit > maxRawBodyLimit {
		limit = maxRawBodyLimit
	}
	storedBody := body
	if len(storedBody) > limit {
		storedBody = storedBody[:limit]
	}
	headers := ""
	if len(resp.Header) > 0 {
		if encoded, err := common.Marshal(resp.Header); err == nil {
			headers = string(encoded)
		}
	}
	return &types.UpstreamRawSnapshot{
		StatusCode: resp.StatusCode,
		ErrorCode:  extractUpstreamErrorCode(body),
		Body:       string(storedBody),
		Headers:    headers,
		RetryAfter: retryAfter,
	}
}

// extractUpstreamErrorCode reads a code from the generic OpenAI-style error
// object. It is only used for the admin raw snapshot; classification never
// depends on it.
func extractUpstreamErrorCode(body []byte) string {
	if len(body) == 0 {
		return ""
	}
	var envelope struct {
		Error json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil || len(envelope.Error) == 0 {
		return ""
	}
	var nested struct {
		Code any `json:"code"`
		Type any `json:"type"`
	}
	if err := json.Unmarshal(envelope.Error, &nested); err != nil {
		return ""
	}
	if nested.Code != nil {
		if value := fmt.Sprintf("%v", nested.Code); value != "" && value != "<nil>" {
			return value
		}
	}
	if nested.Type != nil {
		return fmt.Sprintf("%v", nested.Type)
	}
	return ""
}
