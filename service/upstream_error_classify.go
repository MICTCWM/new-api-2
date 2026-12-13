package service

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
)

// BuildClientError returns the single public error object for a relay failure.
// The result is cached on the error so every exit path (JSON body, SSE error
// event, websocket) serializes the same classification.
func BuildClientError(c *gin.Context, err *types.NewAPIError) *types.ClientError {
	if err == nil {
		return nil
	}
	requestID := ""
	channelID := 0
	if c != nil {
		requestID = c.GetString(common.RequestIdKey)
		channelID = c.GetInt("channel_id")
	}
	if err.PublicError != nil {
		copied := *err.PublicError
		copied.RequestID = requestID
		return &copied
	}
	clientError, mapped := classifyRelayError(err, requestID)
	clientError.RequestID = requestID
	err.PublicError = clientError
	if FingerprintLogRedactionEnabled() {
		RecordUpstreamErrorMetric(channelID, mapped)
	}
	return clientError
}

// BuildClientErrorForClient maps errors raised by the gateway itself (auth,
// routing, request validation) without ever applying the upstream 401/403 ->
// 502 rule.
func BuildClientErrorForClient(c *gin.Context, statusCode int, code string, message string) *types.ClientError {
	requestID := ""
	if c != nil {
		requestID = c.GetString(common.RequestIdKey)
	}
	clientError := &types.ClientError{
		HTTPStatus: statusCode,
		Message:    message,
		Origin:     types.ClientErrorOriginClient,
		RequestID:  requestID,
	}
	switch {
	case statusCode == http.StatusUnauthorized:
		clientError.Type = "authentication_error"
		clientError.Code = "invalid_api_key"
	case statusCode == http.StatusPaymentRequired || code == "insufficient_user_quota" || code == "pre_consume_token_quota_failed":
		clientError.HTTPStatus = http.StatusPaymentRequired
		clientError.Type = "insufficient_quota"
		clientError.Code = "insufficient_quota"
	case statusCode == http.StatusForbidden:
		clientError.Type = "invalid_request_error"
		clientError.Code = "invalid_request"
	case statusCode == http.StatusNotFound:
		clientError.Type = "invalid_request_error"
		clientError.Code = "model_not_found"
	case statusCode == http.StatusTooManyRequests:
		clientError.Type = "rate_limit_error"
		clientError.Code = "rate_limited"
		clientError.Retryable = true
		clientError.Origin = types.ClientErrorOriginGateway
	case statusCode == http.StatusUnavailableForLegalReasons || code == "sensitive_words_detected":
		clientError.HTTPStatus = http.StatusUnavailableForLegalReasons
		clientError.Type = "content_policy_error"
		clientError.Code = "content_policy_violation"
	case statusCode == http.StatusRequestEntityTooLarge:
		clientError.HTTPStatus = http.StatusBadRequest
		clientError.Type = "invalid_request_error"
		clientError.Code = "invalid_request"
	case statusCode >= http.StatusInternalServerError:
		clientError.Type = "server_error"
		clientError.Code = "server_error"
		clientError.Origin = types.ClientErrorOriginGateway
		clientError.Retryable = true
	default:
		clientError.Type = "invalid_request_error"
		clientError.Code = "invalid_request"
	}
	return clientError
}

func classifyRelayError(err *types.NewAPIError, requestID string) (*types.ClientError, bool) {
	statusCode := err.SourceStatusCode
	if statusCode == 0 {
		statusCode = err.StatusCode
	}
	code := string(err.GetErrorCode())
	messageText := strings.ToLower(err.Error())
	param := relayErrorParam(err)

	switch code {
	case string(types.ErrorCodeInsufficientUserQuota), string(types.ErrorCodePreConsumeTokenQuotaFailed), "insufficient_quota":
		return newClientError(http.StatusPaymentRequired, "insufficient_quota", "insufficient_quota", "Insufficient quota.", "", types.ClientErrorOriginClient, false, requestID), true
	case string(types.ErrorCodeSensitiveWordsDetected), string(types.ErrorCodePromptBlocked):
		return newClientError(http.StatusUnavailableForLegalReasons, "content_policy_error", "content_policy_violation", "The request was rejected by the content safety policy.", "", types.ClientErrorOriginClient, false, requestID), true
	case string(types.ErrorCodeModelNotFound):
		return newClientError(http.StatusNotFound, "invalid_request_error", "model_not_found", "The requested model was not found.", "", types.ClientErrorOriginClient, false, requestID), true
	case string(types.ErrorCodeGetChannelFailed):
		return newClientError(http.StatusServiceUnavailable, "upstream_error", "upstream_unavailable", "The upstream model service is temporarily unavailable. Please retry.", "", types.ClientErrorOriginGateway, true, requestID), true
	case string(types.ErrorCodeChannelRateLimited):
		return newClientError(http.StatusTooManyRequests, "rate_limit_error", "rate_limited", rateLimitedMessage(err.RetryAfter), "", types.ClientErrorOriginGateway, true, requestID), true
	case string(types.ErrorCodeEmptyResponse):
		return newClientError(http.StatusBadGateway, "upstream_error", "upstream_empty_response", "The upstream model service returned an empty response. Please retry.", "", types.ClientErrorOriginUpstream, true, requestID), true
	case string(types.ErrorCodeBadResponse), string(types.ErrorCodeBadResponseBody), string(types.ErrorCodeBadResponseStatusCode):
		return newClientError(http.StatusBadGateway, "upstream_error", "bad_response", "The upstream model service returned an invalid response. Please retry.", "", types.ClientErrorOriginUpstream, true, requestID), true
	case string(types.ErrorCodeReadRequestBodyFailed), string(types.ErrorCodeBadRequestBody), string(types.ErrorCodeInvalidRequest):
		return newClientError(http.StatusBadRequest, "invalid_request_error", "invalid_request", "The request is invalid.", "", types.ClientErrorOriginClient, false, requestID), true
	case string(types.ErrorCodeConvertRequestFailed):
		return newClientError(http.StatusBadRequest, "invalid_request_error", "invalid_request", "The request is invalid.", "", types.ClientErrorOriginClient, false, requestID), true
	case string(types.ErrorCodeCountTokenFailed):
		return newClientError(http.StatusInternalServerError, "server_error", "server_error", "Internal server error.", "", types.ClientErrorOriginGateway, true, requestID), true
	}

	if strings.HasPrefix(code, "channel:") {
		return newClientError(http.StatusBadGateway, "upstream_error", "upstream_unavailable", "The upstream model service is temporarily unavailable. Please retry.", "", types.ClientErrorOriginGateway, true, requestID), true
	}
	if strings.Contains(messageText, "timeout") || strings.Contains(messageText, "deadline exceeded") || strings.Contains(messageText, "timed out") {
		return newClientError(http.StatusBadGateway, "upstream_error", "upstream_timeout", "The upstream model service timed out. Please retry.", "", types.ClientErrorOriginUpstream, true, requestID), true
	}

	switch {
	case statusCode == http.StatusUnauthorized || statusCode == http.StatusForbidden:
		// The client key is fine; the gateway's channel credential is not.
		return newClientError(http.StatusBadGateway, "upstream_error", "upstream_auth_failed", "The upstream model service rejected the gateway credentials. Please retry.", "", types.ClientErrorOriginGateway, true, requestID), true
	case statusCode == http.StatusPaymentRequired:
		return newClientError(http.StatusPaymentRequired, "insufficient_quota", "insufficient_quota", "Insufficient quota.", "", types.ClientErrorOriginUpstream, false, requestID), true
	case statusCode == http.StatusNotFound:
		return newClientError(http.StatusNotFound, "invalid_request_error", "model_not_found", "The requested model was not found.", "", types.ClientErrorOriginClient, false, requestID), true
	case statusCode == http.StatusRequestEntityTooLarge:
		return newClientError(http.StatusBadRequest, "invalid_request_error", "context_length_exceeded", "The request exceeds the model's context length limit.", "", types.ClientErrorOriginClient, false, requestID), true
	case statusCode == http.StatusTooManyRequests:
		return newClientError(http.StatusTooManyRequests, "rate_limit_error", "rate_limited", rateLimitedMessage(err.RetryAfter), "", types.ClientErrorOriginUpstream, true, requestID), true
	case statusCode == http.StatusUnavailableForLegalReasons:
		return newClientError(http.StatusUnavailableForLegalReasons, "content_policy_error", "content_policy_violation", "The request was rejected by the content safety policy.", "", types.ClientErrorOriginClient, false, requestID), true
	case statusCode == http.StatusBadRequest || statusCode == http.StatusUnprocessableEntity:
		if param != "" {
			return newClientError(http.StatusBadRequest, "invalid_request_error", "invalid_parameter", fmt.Sprintf("Invalid value for '%s'.", param), param, types.ClientErrorOriginClient, false, requestID), true
		}
		if isMalformedJSONText(messageText) {
			return newClientError(http.StatusBadRequest, "invalid_request_error", "malformed_request", "The request body is not valid JSON.", "", types.ClientErrorOriginClient, false, requestID), true
		}
		if isContextLengthText(messageText) {
			return newClientError(http.StatusBadRequest, "invalid_request_error", "context_length_exceeded", "The request exceeds the model's context length limit.", "", types.ClientErrorOriginClient, false, requestID), true
		}
		return newClientError(http.StatusBadRequest, "invalid_request_error", "invalid_request", "The request is invalid.", "", types.ClientErrorOriginClient, false, requestID), true
	case statusCode == http.StatusOK:
		return newClientError(http.StatusBadGateway, "upstream_error", "bad_response", "The upstream model service returned an invalid response. Please retry.", "", types.ClientErrorOriginUpstream, true, requestID), true
	case statusCode >= http.StatusInternalServerError:
		return newClientError(http.StatusBadGateway, "upstream_error", "upstream_unavailable", "The upstream model service is temporarily unavailable. Please retry.", "", types.ClientErrorOriginUpstream, true, requestID), true
	case statusCode >= http.StatusBadRequest:
		// Unknown 4xx: keep the client-error class but count it as unmapped.
		return newClientError(http.StatusBadRequest, "invalid_request_error", "invalid_request", "The request is invalid.", "", types.ClientErrorOriginClient, false, requestID), false
	default:
		return newClientError(http.StatusInternalServerError, "server_error", "server_error", "Internal server error.", "", types.ClientErrorOriginGateway, true, requestID), false
	}
}

func newClientError(statusCode int, errorType string, code string, message string, param string, origin string, retryable bool, requestID string) *types.ClientError {
	return &types.ClientError{
		HTTPStatus: statusCode,
		Message:    message,
		Type:       errorType,
		Code:       code,
		Param:      param,
		Origin:     origin,
		Retryable:  retryable,
		RequestID:  requestID,
	}
}

func relayErrorParam(err *types.NewAPIError) string {
	if err == nil {
		return ""
	}
	switch value := err.RelayError.(type) {
	case types.OpenAIError:
		return strings.TrimSpace(value.Param)
	case *types.OpenAIError:
		if value != nil {
			return strings.TrimSpace(value.Param)
		}
	}
	return ""
}

func isMalformedJSONText(text string) bool {
	if text == "" {
		return false
	}
	markers := []string{
		"cannot unmarshal",
		"invalid character",
		"unexpected end of json",
		"unmarshal",
		"malformed json",
		"json:",
	}
	for _, marker := range markers {
		if strings.Contains(text, marker) {
			return true
		}
	}
	return false
}

func isContextLengthText(text string) bool {
	if text == "" {
		return false
	}
	markers := []string{
		"context length",
		"context_length",
		"maximum context",
		"context window",
		"too many tokens",
		"token limit",
		"prompt is too long",
	}
	for _, marker := range markers {
		if strings.Contains(text, marker) {
			return true
		}
	}
	return false
}

func rateLimitedMessage(retryAfter string) string {
	if seconds, err := strconv.Atoi(strings.TrimSpace(retryAfter)); err == nil && seconds > 0 {
		return fmt.Sprintf("Too many requests. Please retry after %d seconds.", seconds)
	}
	return "Too many requests. Please retry later."
}

// ErrorLogContent builds the short, vendor-free description stored in
// logs.content when log redaction applies.
func ErrorLogContent(c *gin.Context, err *types.NewAPIError) string {
	if err == nil {
		return ""
	}
	if !FingerprintLogRedactionEnabled() || !FingerprintSanitizeApplies(c) {
		return err.MaskSensitiveErrorWithStatusCode()
	}
	clientError := BuildClientError(c, err)
	content := fmt.Sprintf("status_code=%d, %s", clientError.HTTPStatus, clientError.Code)
	if clientError.Param != "" {
		content += ": " + clientError.Param
	}
	return content
}
