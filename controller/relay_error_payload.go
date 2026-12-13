package controller

import (
	"github.com/QuantumNous/new-api/relaykit/types"

	"github.com/gin-gonic/gin"
)

// claudeErrorPayload keeps the Anthropic envelope while mapping our fixed enum
// onto the type values Anthropic SDKs understand.
func claudeErrorPayload(clientError *types.ClientError) gin.H {
	if clientError == nil {
		return gin.H{}
	}
	claudeType := "api_error"
	switch clientError.Type {
	case "invalid_request_error", "authentication_error", "rate_limit_error":
		claudeType = clientError.Type
	case "insufficient_quota", "content_policy_error":
		claudeType = "invalid_request_error"
	case "server_error":
		claudeType = "api_error"
	case "upstream_error":
		if clientError.HTTPStatus == 503 {
			claudeType = "overloaded_error"
		}
	}
	return gin.H{
		"type":       claudeType,
		"message":    clientError.Message,
		"code":       clientError.Code,
		"param":      clientError.Param,
		"origin":     clientError.Origin,
		"retryable":  clientError.Retryable,
		"request_id": clientError.RequestID,
	}
}

// geminiErrorPayload keeps the Google error envelope: integer code + canonical
// status string, with our diagnostics as additive fields.
func geminiErrorPayload(clientError *types.ClientError) gin.H {
	if clientError == nil {
		return gin.H{}
	}
	status := "INVALID_ARGUMENT"
	switch clientError.HTTPStatus {
	case 401:
		status = "UNAUTHENTICATED"
	case 403, 451:
		status = "PERMISSION_DENIED"
	case 404:
		status = "NOT_FOUND"
	case 402:
		status = "FAILED_PRECONDITION"
	case 429:
		status = "RESOURCE_EXHAUSTED"
	case 500:
		status = "INTERNAL"
	case 502:
		status = "UNAVAILABLE"
	case 503:
		status = "UNAVAILABLE"
	}
	return gin.H{
		"code":       clientError.HTTPStatus,
		"message":    clientError.Message,
		"status":     status,
		"origin":     clientError.Origin,
		"retryable":  clientError.Retryable,
		"request_id": clientError.RequestID,
	}
}

// sanitizedOpenAIError adapts the fixed ClientError to the websocket error
// frame, which only carries the OpenAI error fields.
func sanitizedOpenAIError(clientError *types.ClientError) types.OpenAIError {
	if clientError == nil {
		return types.OpenAIError{}
	}
	return types.OpenAIError{
		Message: clientError.Message,
		Type:    clientError.Type,
		Param:   clientError.Param,
		Code:    clientError.Code,
	}
}
