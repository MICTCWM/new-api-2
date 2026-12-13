package service

import (
	"net/http"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestClassifyTemperatureParameterError(t *testing.T) {
	err := types.WithOpenAIError(types.OpenAIError{
		Message: "The request parameter temperature is invalid or missing. message_zh 请求参数 temperature 无效",
		Type:    "invalid_request_error",
		Code:    "400002",
		Param:   "temperature",
	}, http.StatusBadRequest)

	clientError, mapped := classifyRelayError(err, "0123456789abcdef0123456789abcdef")

	require.True(t, mapped)
	assert.Equal(t, http.StatusBadRequest, clientError.HTTPStatus)
	assert.Equal(t, "invalid_parameter", clientError.Code)
	assert.Equal(t, "temperature", clientError.Param)
	assert.Equal(t, types.ClientErrorOriginClient, clientError.Origin)
	assert.False(t, clientError.Retryable)
	assert.NotContains(t, clientError.Message, "400002")
	assert.NotContains(t, clientError.Message, "message_zh")
}

func TestClassifyUpstreamAuthFailureBecomesGatewayError(t *testing.T) {
	err := types.WithOpenAIError(types.OpenAIError{
		Message: "invalid api key",
		Type:    "authentication_error",
		Code:    "invalid_api_key",
	}, http.StatusUnauthorized)

	clientError, mapped := classifyRelayError(err, "req")

	require.True(t, mapped)
	assert.Equal(t, http.StatusBadGateway, clientError.HTTPStatus)
	assert.Equal(t, "upstream_auth_failed", clientError.Code)
	assert.Equal(t, types.ClientErrorOriginGateway, clientError.Origin)
	assert.True(t, clientError.Retryable)
}

func TestClassifyUnknown4xxFallsBackAndIsUnmapped(t *testing.T) {
	err := types.WithOpenAIError(types.OpenAIError{
		Message: "teapot",
		Type:    "vendor_specific",
		Code:    "418",
	}, http.StatusTeapot)

	clientError, mapped := classifyRelayError(err, "req")

	assert.False(t, mapped)
	assert.Equal(t, http.StatusBadRequest, clientError.HTTPStatus)
	assert.Equal(t, "invalid_request", clientError.Code)
}

func TestNormalizeErrorTextReplacesUpstreamIdentifiers(t *testing.T) {
	text := "Request id: 021797167169127d5288a603f9a5ec332174783e04745d2bb67c5 uuid 652986e3-8641-490e-90dd-3ad11af79e7c"
	normalized := NormalizeErrorText(text, "fedcba9876543210fedcba9876543210")

	assert.NotContains(t, normalized, "021797167169127d5288a603f9a5ec332174783e04745d2bb67c5")
	assert.NotContains(t, normalized, "652986e3-8641-490e-90dd-3ad11af79e7c")
	assert.True(t, strings.Contains(normalized, "fedcba9876543210fedcba9876543210"))
}
