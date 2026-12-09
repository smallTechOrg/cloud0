#!/usr/bin/env bash
# Smoke test of the deployable image against a real Postgres, as on Cloud Run: run `migrate up` like the
# cloud0-migrate job, check `serve` refuses to start without the Zer0 settings, start it with a throwaway Zer0 config
# (no Zer0 is contacted), check the public probe GET /health and the sign-in gate (GET /api/v1/session says Zer0
# sign-in is on, an API call without a
# session gets cloud0's 401, a page redirects to /login, a Zer0 session minted for the throwaway client secret
# works), write a week note, replace the container and read the note back. Run by CI on every PR and before every
# deploy.
#   bash deploy/smoke-image.sh cloud0:ci 'postgres://postgres:postgres@127.0.0.1:5432/cloud0?sslmode=disable'
set -euo pipefail
IMAGE="${1:?usage: $0 <image> <postgres url reachable from the host network>}"
DATABASE_URL="${2:?usage: $0 <image> <postgres url reachable from the host network>}"
NAME="cloud0-smoke-$$"
PORT="${PORT:-8087}"
SITE="http://127.0.0.1:${PORT}"
URL="${SITE}/api/v1"
WEEK=2026-W20
NOTE="smoke test $(date -u +%Y%m%dT%H%M%SZ)"
ZER0_SECRET="smoke-$$-$RANDOM-$RANDOM"
ZER0_TENANT=smoke
trap 'docker rm -f "$NAME" >/dev/null 2>&1 || true' EXIT

# Throwaway config: serve only needs it to be valid; with no credentials the GCP sources report errors, never crash.
# The Zer0 issuer is never contacted: nobody goes through "Sign in with Google" here.
BASE_ENV=(-e CLOUD0_DATABASE_URL="$DATABASE_URL" -e CLOUD0_PORT="$PORT"
     -e CLOUD0_GCP_PROJECTS=ci-project -e CLOUD0_BIGQUERY_PROJECT=ci-project
     -e CLOUD0_BILLING_EXPORT_TABLE=ci-project.ci_dataset.ci_table)
ENV=("${BASE_ENV[@]}" -e CLOUD0_PUBLIC_URL="$SITE" -e CLOUD0_ZER0_ISSUER=https://zer0.invalid
     -e CLOUD0_ZER0_TENANT="$ZER0_TENANT" -e CLOUD0_ZER0_CLIENT_ID=cloud0 -e CLOUD0_ZER0_CLIENT_SECRET="$ZER0_SECRET")

fail() { echo "$1" >&2; exit 1; }

b64url() { openssl base64 -A | tr '+/' '-_' | tr -d '='; }

# session ROLE: a cloud0_user cookie value as cloud0 issues it after Zer0 sign-in, sealed with the throwaway client
# secret (internal/httpapi/auth_zer0.go: seal; internal/testenv/zer0session.go is the Go twin).
session() {
  local key payload
  key="$(printf 'cloud0 zer0 session key\0%s' "$ZER0_SECRET" | openssl dgst -sha256 -binary | od -An -v -tx1 | tr -d " \n")"
  payload="$(printf '{"sub":"u_smoke","email":"smoke@example.com","name":"Smoke","tenant":"%s","role":"%s","exp":%s}' \
    "$ZER0_TENANT" "$1" "$(( $(date +%s) + 3600 ))" | b64url)"
  printf '%s.%s' "$payload" "$(printf 'cloud0-user|%s' "$payload" | openssl dgst -sha256 -mac HMAC -macopt "hexkey:${key}" -binary | b64url)"
}

start() {
  docker run -d --name "$NAME" --network host "${ENV[@]}" "$IMAGE" serve >/dev/null
  for _ in $(seq 1 60); do
    if curl -fs -m 5 -b "$COOKIE" -o /dev/null "${URL}/health"; then return 0; fi  # silent: refused until cloud0 listens
    if [ "$(docker inspect -f '{{.State.Running}}' "$NAME")" != true ]; then break; fi
    sleep 1
  done
  docker logs "$NAME"
  fail "cloud0 did not become healthy"
}

stop() { docker stop -t 10 "$NAME" >/dev/null; docker rm "$NAME" >/dev/null; }

echo "1. migrate up (as the cloud0-migrate job does)"
docker run --rm --network host "${ENV[@]}" "$IMAGE" migrate up

echo "2. serve refuses to start without the Zer0 settings"
out="$(docker run --rm --network host "${BASE_ENV[@]}" "$IMAGE" serve 2>&1)" && fail "serve started without Zer0: $out"
printf '%s' "$out" | grep -q CLOUD0_ZER0_CLIENT_SECRET || fail "serve without Zer0 did not name the missing settings: $out"

echo "3. serve: sign-in gate"
COOKIE="cloud0_user=$(session editor)"
start
session_body="$(curl -fsS -m 10 "${URL}/session")"
printf '%s' "$session_body" | grep -q '"sign_in":{"zer0":true}' || fail "/api/v1/session does not say Zer0 sign-in is on: $session_body"
body="$(curl -s -m 10 -w ' %{http_code}' "${SITE}/health")"
case "$body" in '{"status":"ok","version":"dev"}'*' 200') ;; *) fail "the public probe GET /health got '$body', want 200 {\"status\":\"ok\",\"version\":\"dev\"}" ;; esac
body="$(curl -s -m 10 -w ' %{http_code}' "${URL}/health")"
case "$body" in *'"unauthorized"'*' 401') ;; *) fail "an API call without a session got '$body', want cloud0's 401" ;; esac
curl -fs -m 10 "${SITE}/" | grep -q 'Request access' || fail "the public landing page at / did not render"
page="$(curl -s -m 10 -o /dev/null -w '%{http_code} %{redirect_url}' "${SITE}/app")"
[ "$page" = "303 ${SITE}/login?next=%2Fapp" ] || fail "the app without a session got '$page', want 303 to /login"
code="$(curl -s -m 10 -o /dev/null -w '%{http_code}' -X POST -H 'Content-Type: application/json' \
  -d '{"name":"Smoke Test","email":"smoke@example.com"}' "${URL}/access-requests")"
[ "$code" = 202 ] || fail "a public access request got $code, want 202"
curl -fs -m 10 "${SITE}/login" | grep -q 'Sign in with Google' || fail "the /login page did not render"
code="$(curl -s -m 10 -o /dev/null -w '%{http_code}' -X POST -H 'Content-Type: application/json' -d '{"password":"x"}' "${URL}/login")"
[ "$code" = 401 ] || fail "the removed password sign-in POST /api/v1/login got $code, want 401"
code="$(curl -s -m 10 -b "$COOKIE" -o /dev/null -w '%{http_code}' "${URL}/health")"
[ "$code" = 200 ] || fail "a Zer0 session got $code, want 200"
echo "   session says Zer0, /health public, API 401, landing page public, app -> /login, access request accepted, a Zer0 session works"

echo "4. a week note survives replacing the container"
curl -fsS -m 10 -b "$COOKIE" -X PUT -H 'Content-Type: application/json' \
  -d "{\"body\":\"${NOTE}\"}" "${URL}/annotations/${WEEK}" >/dev/null
stop
start
got="$(curl -sS -m 10 -b "$COOKIE" "${URL}/annotations/${WEEK}" || true)"
stop
printf '%s' "$got" | grep -qF "$NOTE" || fail "the note did not survive; got: $got"
echo "ok: migrations, sign-in and data in Postgres all work from the image"
