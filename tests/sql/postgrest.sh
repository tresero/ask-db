#!/bin/bash
# Checks ask-db.sql through a real PostgREST (the one on this machine, or $POSTGREST), against the throwaway database
# test.sh made: a POST to ask_run runs read-only, the pre-request time limit stops a slow query, and the person's
# token decides what they see. Arguments: the database's host port.
set -euo pipefail
pg_port=$1
POSTGREST=${POSTGREST:-$(command -v postgrest)}
dir=$(mktemp -d)
trap 'kill "$pid" 2>/dev/null || true; rm -rf "$dir"' EXIT
secret=ask-db-test-secret-at-least-32-characters-long
port=$(python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1])')
cat > "$dir/conf" <<CONF
db-uri = "postgres://authenticator:test@127.0.0.1:$pg_port/app"
db-schemas = "api"
db-pre-request = "api.pre_request"
server-host = "127.0.0.1"
server-port = $port
jwt-secret = "$secret"
CONF
"$POSTGREST" "$dir/conf" > "$dir/log" 2>&1 &
pid=$!

b64() { openssl base64 -A | tr '+/' '-_' | tr -d '='; }
jwt() {
  local h p
  h=$(printf '{"alg":"HS256","typ":"JWT"}' | b64)
  p=$(printf '%s' "$1" | b64)
  printf '%s.%s.%s' "$h" "$p" "$(printf '%s.%s' "$h" "$p" | openssl dgst -sha256 -hmac "$secret" -binary | b64)"
}
org1=$(jwt '{"role":"web_user","org":1,"email":"ann@example.org"}')
org2=$(jwt '{"role":"web_user","org":2,"email":"bo@example.org"}')

# Ready once a signed-in call gets past "can't connect" (000) and "loading the schema" (503). A call without a token
# is refused before the schema is loaded, so it can't tell.
for _ in $(seq 100); do
  code=$(curl -s -o /dev/null -w '%{http_code}' -X POST "http://127.0.0.1:$port/rpc/ask_schema" \
    -H "Authorization: Bearer $org1" -H 'Content-Type: application/json' -d '{}' || true)
  [[ $code != 000 && $code != 503 ]] && break
  sleep 0.2
done

fail=0
check() { # name, expected status, expected text, curl arguments...
  local name=$1 want=$2 text=$3; shift 3
  local out status
  out=$(curl -s -w '\n%{http_code}' "$@")
  status=${out##*$'\n'}
  out=${out%$'\n'*}
  if [[ $status != "$want" || $out != *"$text"* ]]; then
    echo "FAIL $name: $status $out"
    fail=1
  fi
}
api=http://127.0.0.1:$port
run() { check "$1" "$2" "$3" -X POST "$api/rpc/ask_run" -H "Authorization: Bearer $4" -H 'Content-Type: application/json' -d "$5"; }

run "read-only POST, org 1" 200 '"rows" : [["a"], ["b"]]' "$org1" '{"query": "select body from note order by body"}'
run "org 2" 200 '"rows" : [["secret"]]' "$org2" '{"query": "select body from note"}'
run "settings" 200 '[[42]]' "$org1" '{"query": "select {{n}}::int + 1 as x", "settings": {"n": 41}}'
run "time limit" 500 '57014' "$org1" '{"query": "select pg_sleep(5) as s"}'
run "set_config refused" 403 '42501' "$org1" '{"query": "select set_config($$role$$, $$authenticator$$, true) as x"}'
run "no write" 400 '' "$org1" '{"query": "delete from note returning *"}'
run "no token" 401 '' "" '{"query": "select 1 as one"}'
check "schema" 200 '"name" : "note"' -X POST "$api/rpc/ask_schema" -H "Authorization: Bearer $org1" -H 'Content-Type: application/json' -d '{}'
check "save" 201 '' -X POST "$api/ask_saved" -H "Authorization: Bearer $org2" -H 'Content-Type: application/json' \
  -d '{"name": "Notes", "query": "select body from note"}'
check "saved_by" 200 '"saved_by":"bo@example.org"' "$api/ask_saved?select=saved_by" -H "Authorization: Bearer $org1"
check "correct" 201 '' -X POST "$api/ask_correction" -H "Authorization: Bearer $org1" -H 'Content-Type: application/json' \
  -d '{"note": "A note is a row of note.", "question": "Which notes?"}'
check "notes" 200 '["A note is a row of note."]' -X POST "$api/rpc/ask_notes" -H "Authorization: Bearer $org1" \
  -H 'Content-Type: application/json' -d '{}'
if [[ $fail != 0 ]]; then
  echo "--- PostgREST log"; cat "$dir/log"
  exit 1
fi
echo "PostgREST checks: PASS"
