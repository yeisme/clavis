#!/usr/bin/env bash
set -euo pipefail

# Provider smoke has two deliberately separate modes:
#   offline  deterministic contract checks with no network or credentials
#   real     the offline checks plus one live text and one live Vision request
#
# Real mode speaks the OpenAI-compatible /chat/completions contract. The
# negative paths (missing key, timeout, and no Herdr) stay deterministic and
# are always run by the offline portion so a provider cannot hide a regression.

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd -P)"
MODE="${1:-offline}"

cd "$ROOT_DIR"

run_offline() {

  echo "provider-smoke offline: text, Vision, missing-key, timeout"
  go test -count=1 ./pkg/core/ai \
    -run '^TestRuntimeSmokeProvider(PathsHaveStableCodes|ErrorRedactsResponseSecret)$'

  echo "provider-smoke offline: no Herdr fallback"
  go test -count=1 ./pkg/core/agentsession \
    -run '^TestRuntimeSmokeNoHerdrHasStableCode$'
}

completion_url() {
  local base="${1%/}"
  case "$base" in
    */chat/completions) printf '%s\n' "$base" ;;
    *) printf '%s/chat/completions\n' "$base" ;;
  esac
}

require_real_config() {
  : "${CLAVIS_PROVIDER_BASE_URL:?real mode requires CLAVIS_PROVIDER_BASE_URL}"
  : "${CLAVIS_PROVIDER_API_KEY:?real mode requires CLAVIS_PROVIDER_API_KEY}"
  : "${CLAVIS_PROVIDER_MODEL:?real mode requires CLAVIS_PROVIDER_MODEL}"
}

run_real_request() {
  local label="$1"
  local url="$2"
  local payload="$3"
  local response_file status
  response_file="$(mktemp)"
  trap 'rm -f "$response_file"' RETURN

  status="$(curl --fail-with-body --silent --show-error \
    --connect-timeout 10 --max-time "${CLAVIS_PROVIDER_TIMEOUT_SECONDS:-30}" \
    -o "$response_file" -w '%{http_code}' \
    -H 'Content-Type: application/json' \
    -H "Authorization: Bearer ${CLAVIS_PROVIDER_API_KEY}" \
    --data "$payload" "$url" || true)"

  case "$status" in
    2??)
      if ! grep -Eq '"choices"|"content"' "$response_file"; then
        echo "provider-smoke real ${label}: HTTP ${status} without a completion payload" >&2
        return 1
      fi
      echo "provider-smoke real ${label}: HTTP ${status}"
      ;;
    *)
      echo "provider-smoke real ${label}: HTTP ${status:-transport-error}" >&2
      return 1
      ;;
  esac
}

run_real() {
  require_real_config
  local url text_payload vision_payload
  url="$(completion_url "$CLAVIS_PROVIDER_BASE_URL")"
  text_payload="$(printf '{"model":"%s","stream":false,"messages":[{"role":"user","content":"Reply with the single word OK."}]}' "$CLAVIS_PROVIDER_MODEL")"
  vision_payload="$(printf '{"model":"%s","stream":false,"messages":[{"role":"user","content":[{"type":"text","text":"What color is this 1x1 image? Reply with one word."},{"type":"image_url","image_url":{"url":"data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII="}}]}]}' "$CLAVIS_PROVIDER_MODEL")"

  run_real_request text "$url" "$text_payload"
  run_real_request vision "$url" "$vision_payload"
}

case "$MODE" in
  offline)
    run_offline
    ;;
  real)
    run_offline
    run_real
    ;;
  *)
    echo "usage: $0 [offline|real]" >&2
    exit 2
    ;;
esac
