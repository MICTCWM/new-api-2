package types

// Origin values used by ClientError. They describe which side caused the
// failure, not which vendor produced the upstream body.
const (
	ClientErrorOriginClient   = "client"
	ClientErrorOriginGateway  = "gateway"
	ClientErrorOriginUpstream = "upstream"
)

// UpstreamRawSnapshot carries the untouched upstream error material. It is
// stored in the admin-only log payload table and must never be serialized into
// a client response.
type UpstreamRawSnapshot struct {
	StatusCode    int    `json:"status_code"`
	ErrorCode     string `json:"error_code,omitempty"`
	Body          string `json:"body,omitempty"`
	Headers       string `json:"headers,omitempty"`
	RetryAfter    string `json:"retry_after,omitempty"`
	OtherSnapshot string `json:"other_snapshot,omitempty"`
}

// ClientError is the single public error shape returned by the gateway. The
// JSON field set is fixed: clients can rely on message/type/code/param/origin/
// retryable/request_id regardless of which upstream produced the failure.
type ClientError struct {
	// HTTPStatus is the status code written on the wire. It is not serialized.
	HTTPStatus int    `json:"-"`
	Message    string `json:"message"`
	Type       string `json:"type"`
	Code       string `json:"code"`
	Param      string `json:"param,omitempty"`
	Origin     string `json:"origin"`
	Retryable  bool   `json:"retryable"`
	RequestID  string `json:"request_id"`
}
