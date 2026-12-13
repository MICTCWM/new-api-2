# Gateway error codes

All errors returned by the OpenAI-compatible endpoints share one shape:

```json
{"error":{"message":"...","type":"...","code":"...","param":"...","origin":"client|gateway|upstream","retryable":true,"request_id":"..."}}
```

`request_id` matches the `X-Request-Id` response header and the gateway usage log.

| code | HTTP | type | origin | retryable | Meaning | What the client should do |
|---|---|---|---|---|---|---|
| invalid_parameter | 400 | invalid_request_error | client | no | A request field is missing or out of range; `param` names it | Fix the field and retry |
| malformed_request | 400 | invalid_request_error | client | no | The request body is not valid JSON | Fix the payload |
| invalid_request | 400 | invalid_request_error | client | no | The request is otherwise invalid | Fix the request |
| invalid_api_key | 401 | authentication_error | client | no | The API key is missing, invalid or expired | Use a valid key |
| insufficient_quota | 402 | insufficient_quota | client | no | The account has no remaining quota | Top up and retry |
| model_not_found | 404 | invalid_request_error | client | no | The requested model does not exist or has no available channel | Check the model name |
| context_length_exceeded | 400 | invalid_request_error | client | no | The prompt exceeds the model context window | Shorten the prompt |
| content_policy_violation | 451 | content_policy_error | client | no | The request was rejected by the content safety policy | Change the content |
| rate_limited | 429 | rate_limit_error | gateway/upstream | yes | Too many requests; honor `Retry-After` when present | Back off and retry |
| upstream_auth_failed | 502 | upstream_error | gateway | yes | The gateway's channel credential was rejected upstream | Retry; report if it persists |
| upstream_timeout | 502 | upstream_error | upstream | yes | The upstream model service timed out | Retry |
| upstream_empty_response | 502 | upstream_error | upstream | yes | The upstream returned an empty response | Retry |
| upstream_unavailable | 502/503 | upstream_error | gateway/upstream | yes | No upstream is currently usable | Retry with backoff |
| bad_response | 502 | upstream_error | upstream | yes | The upstream returned an invalid completion payload | Retry |
| server_error | 500 | server_error | gateway | yes | Internal gateway error | Retry; report with `request_id` |

Callers should branch on `code` and `retryable`, not on `message`, and include `request_id` in support requests.
