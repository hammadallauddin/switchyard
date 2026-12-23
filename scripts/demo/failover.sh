#!/bin/sh
# Watch the gateway fail over: with the local-llm stack up (make
# up-local-llm), a call is answered by the local model; with Ollama stopped,
# the same call is answered by Gemini, and the client sees no error; with
# Ollama back, calls return to it (one failure does not open its breaker;
# five in a row would, for 30 seconds).
#
# Usage: scripts/demo/failover.sh
# Env:   BASE_URL (default http://localhost:8080)
# It creates a demo team and key through the admin API (the admin token is
# read from deploy/secrets/, never printed) and revokes the key at the end.
set -eu

base=${BASE_URL:-http://localhost:8080}
compose="docker compose -f deploy/compose.yaml -f deploy/compose.local-llm.yaml"
admin_token=$(cat deploy/secrets/admin_token)

admin() { # method path [body]
	curl -fsS -X "$1" "$base$2" -H "Authorization: Bearer $admin_token" \
		-H 'Content-Type: application/json' ${3:+-d "$3"}
}
field() { sed -n "s/.*\"$1\":\"\([^\"]*\)\".*/\1/p"; }

team=$(admin POST /admin/v1/teams \
	"{\"slug\":\"failover-demo-$(date +%s)\",\"name\":\"Failover demo\",\"rps\":10,\"burst\":10}" | field id)
issued=$(admin POST "/admin/v1/teams/$team/keys" '{"name":"failover demo"}')
key=$(printf '%s' "$issued" | field key)
key_id=$(printf '%s' "$issued" | field id)
trap 'admin POST "/admin/v1/keys/$key_id/revoke" >/dev/null' EXIT
sleep 2 # the replicas pick up new keys within a second

ask() { # label
	start=$(date +%s)
	provider=$(curl -sS -o /dev/null -D - "$base/v1/chat/completions" \
		-H "Authorization: Bearer $key" -H 'Content-Type: application/json' \
		-d '{"messages":[{"role":"user","content":"Say hello in five words."}]}' |
		tr -d '\r' | sed -n 's/^[Xx]-[Ss]witchyard-[Pp]rovider: //p')
	echo "$1: answered by ${provider:-nobody} in $(($(date +%s) - start))s"
}

ask "1. Ollama up     "
$compose stop ollama >/dev/null 2>&1
ask "2. Ollama stopped"
$compose up -d --wait ollama >/dev/null 2>&1
ask "3. Ollama back   "
