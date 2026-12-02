#!/usr/bin/env bash
# Проверка подсистемы диалогов (ДЗ-5) против запущенного стека.
#
#   docker compose up -d --build
#   load/dialog-smoke.sh
#
# Требуются curl и jq. Переменные:
#   BASE_URL       по умолчанию http://localhost:8080
#   GAGA_PEERS     сколько собеседников создать «ледяной Гаге» (по умолчанию 60)
#   CHECK_SHARDS   0 — пропустить проверку распределения по шардам
set -uo pipefail

BASE_URL="${BASE_URL:-http://localhost:8080}"
GAGA_PEERS="${GAGA_PEERS:-60}"
CHECK_SHARDS="${CHECK_SHARDS:-1}"

BODY_FILE=$(mktemp)
trap 'rm -f "$BODY_FILE"' EXIT

LAST_CODE=""
LAST_BODY=""
FAILS=0

pass() { printf '  ok   %s\n' "$*"; }
fail() { printf '  FAIL %s\n' "$*"; FAILS=$((FAILS + 1)); }
section() { printf '\n== %s ==\n' "$*"; }

check() { # got want message
	if [ "$1" = "$2" ]; then pass "$3"; else fail "$3 (got '$1', want '$2')"; fi
}

http() { # method path token [body]
	local method=$1 path=$2 token=${3:-} body=${4:-}
	local args=(-sS -o "$BODY_FILE" -w '%{http_code}' -X "$method" "$BASE_URL$path")
	if [ -n "$token" ]; then args+=(-H "Authorization: Bearer $token"); fi
	if [ -n "$body" ]; then args+=(-H "Content-Type: application/json" -d "$body"); fi
	LAST_CODE=$(curl "${args[@]}")
	LAST_BODY=$(cat "$BODY_FILE")
}

register_user() { # username -> id
	http POST /user/register "" "{
		\"username\": \"$1\",
		\"password\": \"secret123\",
		\"first_name\": \"Dialog\",
		\"last_name\": \"Test\",
		\"birth_date\": \"1990-01-01\",
		\"gender\": \"other\",
		\"interests\": [],
		\"city\": \"Moscow\"
	}"
	if [ "$LAST_CODE" != "201" ]; then
		echo "register $1 failed: $LAST_CODE $LAST_BODY" >&2
		exit 1
	fi
	jq -r .id <<<"$LAST_BODY"
}

login_user() { # username -> token
	http POST /login "" "{\"username\": \"$1\", \"password\": \"secret123\"}"
	if [ "$LAST_CODE" != "200" ]; then
		echo "login $1 failed: $LAST_CODE $LAST_BODY" >&2
		exit 1
	fi
	jq -r .token <<<"$LAST_BODY"
}

send() { # token peer text -> status
	http POST "/dialog/$2/send" "$1" "$(jq -nc --arg t "$3" '{text: $t}')"
	echo "$LAST_CODE"
}

list_dialog() { # token peer
	http GET "/dialog/$2/list" "$1"
}

suffix="$(date +%s)$RANDOM"
alice="dlg_alice_$suffix"
bob="dlg_bob_$suffix"
carol="dlg_carol_$suffix"

section "users"
alice_id=$(register_user "$alice")
alice_token=$(login_user "$alice")
bob_id=$(register_user "$bob")
bob_token=$(login_user "$bob")
carol_id=$(register_user "$carol")
carol_token=$(login_user "$carol")
pass "alice=$alice_id bob=$bob_id carol=$carol_id"

section "send and read a dialog"
check "$(send "$alice_token" "$bob_id" "привет, как дела?")" 200 "POST /dialog/{id}/send"
check "$(send "$bob_token" "$alice_id" "нормально, а у тебя?")" 200 "reply with the mirrored path"
check "$(send "$alice_token" "$bob_id" "тоже хорошо")" 200 "third message"

list_dialog "$alice_token" "$bob_id"
check "$LAST_CODE" 200 "GET /dialog/{id}/list"
check "$(jq 'length' <<<"$LAST_BODY")" 3 "the dialog has three messages"
check "$(jq -c '[.[] | {from, to, text}]' <<<"$LAST_BODY")" \
	"$(jq -nc --argjson a "$alice_id" --argjson b "$bob_id" \
		'[{from:$a,to:$b,text:"привет, как дела?"},{from:$b,to:$a,text:"нормально, а у тебя?"},{from:$a,to:$b,text:"тоже хорошо"}]')" \
	"messages keep their order, sender and receiver"
check "$(jq -r '.[0].text' <<<"$LAST_BODY")" "привет, как дела?" "oldest message comes first"

list_dialog "$bob_token" "$alice_id"
bob_view=$(jq -c . <<<"$LAST_BODY")
list_dialog "$alice_token" "$bob_id"
alice_view=$(jq -c . <<<"$LAST_BODY")
check "$alice_view" "$bob_view" "both participants see the same dialog"

section "dialogs are isolated"
list_dialog "$alice_token" "$carol_id"
check "$LAST_CODE" 200 "list of an empty dialog"
check "$(jq 'length' <<<"$LAST_BODY")" 0 "an unrelated user sees an empty dialog"

section "validation"
http POST "/dialog/$bob_id/send" "$alice_token" '{"text":"   "}'
check "$LAST_CODE" 400 "empty text is rejected"
http POST "/dialog/$bob_id/send" "$alice_token" ''
check "$LAST_CODE" 400 "missing body is rejected"
http POST "/dialog/$bob_id/send" "" '{"text":"hi"}'
check "$LAST_CODE" 401 "no bearer token is rejected"
http POST "/dialog/abc/send" "$alice_token" '{"text":"hi"}'
check "$LAST_CODE" 400 "non-numeric user id is rejected"
http POST "/dialog/999999999/send" "$alice_token" '{"text":"hi"}'
check "$LAST_CODE" 200 "messages to unknown users are stored (no FK across shards)"

section "self dialog"
check "$(send "$alice_token" "$alice_id" "заметка для себя")" 200 "a user can write to themselves"
list_dialog "$alice_token" "$alice_id"
check "$(jq 'length' <<<"$LAST_BODY")" 1 "the self dialog has one message"

if [ "$CHECK_SHARDS" = "1" ]; then
	section "shard distribution"
	# «Леди Гага»: один пользователь пишет многим собеседникам. Схема должна
	# разложить его сообщения по всем шардам, а не в один.
	gaga="dlg_gaga_$suffix"
	gaga_id=$(register_user "$gaga")
	gaga_token=$(login_user "$gaga")
	for i in $(seq 1 "$GAGA_PEERS"); do
		peer=$(register_user "dlg_peer_${suffix}_$i")
		send "$gaga_token" "$peer" "message $i" >/dev/null
	done
	pass "gaga sent to $GAGA_PEERS peers"

	http GET /admin/dialog/shards "$gaga_token"
	check "$LAST_CODE" 200 "GET /admin/dialog/shards"
	local_total=$(jq '[.status.physical_shards[].messages] | add' <<<"$LAST_BODY" 2>/dev/null || echo 0)
	nonzero=$(jq '[.status.physical_shards[] | select(.messages > 0)] | length' <<<"$LAST_BODY" 2>/dev/null || echo 0)
	if [ "${nonzero:-0}" -ge 2 ]; then
		pass "gaga's messages are spread over $nonzero physical shards (total $local_total)"
	else
		fail "gaga's messages landed on $nonzero shard(s); expected at least 2"
	fi
	check "$(jq -r '.status.physical_shards | length' <<<"$LAST_BODY")" 3 "three physical shards are registered"
	check "$(jq -r '.status.virtual_shards' <<<"$LAST_BODY")" 1024 "1024 virtual shards"
fi

section "stats"
http GET /admin/dialog/shards "$alice_token"
echo "$LAST_BODY" | jq '{status: .status, stats: .stats}' 2>/dev/null || echo "$LAST_BODY"

printf '\n'
if [ "$FAILS" -gt 0 ]; then
	printf 'FAILED: %d check(s)\n' "$FAILS"
	exit 1
fi
printf 'OK: all checks passed\n'
