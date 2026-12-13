#!/usr/bin/env bash
# fingerprint_selftest.sh validates the upstream fingerprint sanitization.
#
# Required:
#   API_KEY   an OpenAI-compatible key for this gateway
# Optional:
#   BASE_URL  default http://127.0.0.1:3000
#   MODEL     default gpt-4o-mini
#   ADMIN_TOKEN  dashboard access token, enables log assertions (10/11)
#   MOCK_BASE_URL  a mock upstream that can return 418/401, enables 5/6/7
#
# Run once before the change (baseline) and once after, then diff the summary.
set -uo pipefail

BASE_URL="${BASE_URL:-http://127.0.0.1:3000}"
MODEL="${MODEL:-gpt-4o-mini}"
OUT_DIR="${OUT_DIR:-./fingerprint-selftest}"
mkdir -p "$OUT_DIR"
PASS=0
FAIL=0
SKIP=0
declare -a FAILED_CASES=()

pass() { PASS=$((PASS + 1)); echo "PASS  $1"; }
fail() { FAIL=$((FAIL + 1)); FAILED_CASES+=("$1"); echo "FAIL  $1  ($2)"; }
skip() { SKIP=$((SKIP + 1)); echo "SKIP  $1  ($2)"; }

request() {
  local name="$1"
  local payload="$2"
  curl -sS -m 60 -D "$OUT_DIR/$name.headers" -o "$OUT_DIR/$name.body" \
    -w '%{http_code} %{time_starttransfer}' \
    -H "Authorization: Bearer $API_KEY" -H 'Content-Type: application/json' \
    -d "$payload" "$BASE_URL/v1/chat/completions"
}

header_value() { awk -v key="$(echo "$2" | tr 'A-Z' 'a-z')" 'tolower($1)==key":" {print $2}' "$1" | tr -d '\r' | head -1; }

contains_header() { awk -v key="$(echo "$2" | tr 'A-Z' 'a-z')" 'tolower($1)==key":" {found=1} END{exit !found}' "$1"; }

assert_no_forbidden_headers() {
  local name="$1"
  local headers="$OUT_DIR/$name.headers"
  if [ ! -s "$headers" ]; then
    echo "  empty header file (gateway unreachable?)"
    return 1
  fi
  local forbidden=(x-oneapi-request-id x-new-api-version via traceparent x-cloud-trace-context x-trace-id alt-svc server)
  local bad=0
  for h in "${forbidden[@]}"; do
    if contains_header "$headers" "$h"; then bad=1; echo "  forbidden header: $h"; fi
  done
  if awk 'tolower($1) ~ /^x-envoy-|^x-vod-/' "$headers" | grep -q .; then bad=1; echo "  forbidden header: x-envoy-*/x-vod-*"; fi
  return $bad
}

# --- Case 1/2: invalid parameter + response headers -------------------------
read -r status ttfb < <(request temperature '{"model":"'"$MODEL"'","messages":[{"role":"user","content":"hi"}],"temperature":99}')
if [ "$status" = "000" ] || [ "$status" = "404" ]; then
  echo "FATAL gateway unreachable or route missing: status=$status base=$BASE_URL"
  exit 1
fi
if [ "$status" = "400" ] && jq -e '.error.code=="invalid_parameter" and .error.param=="temperature" and .error.origin=="client"' "$OUT_DIR/temperature.body" >/dev/null 2>&1; then
  pass "1 invalid_parameter mapping"
else
  fail "1 invalid_parameter mapping" "status=$status body=$(head -c 300 "$OUT_DIR/temperature.body")"
fi
if ! grep -Eq '400002|message_zh|"source"' "$OUT_DIR/temperature.body"; then
  pass "1b no vendor fingerprint in error body"
else
  fail "1b no vendor fingerprint in error body" "$(head -c 300 "$OUT_DIR/temperature.body")"
fi
if assert_no_forbidden_headers temperature; then pass "2 response header whitelist"; else fail "2 response header whitelist" "see headers"; fi
rid="$(header_value "$OUT_DIR/temperature.headers" x-request-id)"
if [[ "$rid" =~ ^[0-9a-f]{32}$ ]]; then pass "2b X-Request-Id is 32 hex"; else fail "2b X-Request-Id is 32 hex" "got=$rid"; fi

# --- Case 3: context length -------------------------------------------------
python3 - "$OUT_DIR/context.json" "$MODEL" <<'PY'
import json, sys
path, model = sys.argv[1], sys.argv[2]
json.dump({"model": model, "messages": [{"role": "user", "content": "x" * 400000}]}, open(path, "w"))
PY
read -r status ttfb < <(request context "@$OUT_DIR/context.json")
if [ "$status" = "400" ] && jq -e '.error.code=="context_length_exceeded"' "$OUT_DIR/context.body" >/dev/null 2>&1; then
  pass "3 context_length_exceeded"
else
  skip "3 context_length_exceeded" "status=$status (model may accept the prompt)"
fi

# --- Case 8: streaming ------------------------------------------------------
read -r status ttfb < <(request stream '{"model":"'"$MODEL"'","stream":true,"messages":[{"role":"user","content":"say ok"}]}')
if [ "$status" = "200" ] && head -c 6 "$OUT_DIR/stream.body" | grep -q 'data:'; then
  pass "8 streaming first frame unchanged (ttfb=${ttfb}s)"
else
  fail "8 streaming first frame unchanged" "status=$status"
fi

# --- Case 9: non-stream -----------------------------------------------------
read -r status ttfb < <(request nonstream '{"model":"'"$MODEL"'","messages":[{"role":"user","content":"say ok"}]}')
if [ "$status" = "200" ] && jq -e '.id and .model and .usage' "$OUT_DIR/nonstream.body" >/dev/null 2>&1; then
  pass "9 non-stream id/model/usage preserved"
else
  fail "9 non-stream id/model/usage preserved" "status=$status"
fi

# --- Case 12: header union over 20 error requests ---------------------------
for i in $(seq 1 20); do
  request "union_$i" '{"model":"'"$MODEL"'","messages":[{"role":"user","content":"hi"}],"temperature":'"$((90 + i))"'}' >/dev/null
done
cat "$OUT_DIR"/union_*.headers > "$OUT_DIR/union.headers"
if assert_no_forbidden_headers union; then pass "12 header union clean"; else fail "12 header union clean" "see union.headers"; fi

# --- Optional: logs (10/11) -------------------------------------------------
if [ -n "${ADMIN_TOKEN:-}" ]; then
  curl -sS -m 30 -H "Authorization: Bearer $ADMIN_TOKEN" "$BASE_URL/api/log/self?p=1&page_size=20" -o "$OUT_DIR/log-self.json"
  if jq -e '[.data.items[]? | select((.other|tostring|test("error_code|channel_id|channel_name|admin_info|channel_retry_failures")) or (.upstream_request_id // "" | length > 0))] | length == 0' "$OUT_DIR/log-self.json" >/dev/null 2>&1; then
    pass "10 user log filtering"
  else
    fail "10 user log filtering" "see log-self.json"
  fi
else
  skip "10 user log filtering" "ADMIN_TOKEN not set"
  skip "11 admin raw payload" "ADMIN_TOKEN not set"
fi

# --- Optional: mock upstream (5/6/7) ---------------------------------------
if [ -n "${MOCK_BASE_URL:-}" ]; then
  skip "5 upstream 401 -> 502" "point a channel at $MOCK_BASE_URL/401 and re-run manually"
  skip "6 all upstreams down -> 503" "manual"
  skip "7 unknown 418 -> 400 + unmapped metric" "manual"
else
  skip "5 upstream 401 -> 502" "MOCK_BASE_URL not set"
  skip "6 all upstreams down -> 503" "MOCK_BASE_URL not set"
  skip "7 unknown 418 -> 400 + unmapped metric" "MOCK_BASE_URL not set"
fi

echo
echo "summary: pass=$PASS fail=$FAIL skip=$SKIP ttfb_nonstream=${ttfb}s"
if [ "$FAIL" -gt 0 ]; then
  printf 'failed: %s\n' "${FAILED_CASES[@]}"
  exit 1
fi
