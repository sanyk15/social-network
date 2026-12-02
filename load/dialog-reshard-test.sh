#!/usr/bin/env bash
# Проверка онлайн-решардинга (ДЗ-5).
#
#   docker compose up -d --build
#   load/dialog-reshard-test.sh
#
# Сценарий: два пользователя переписываются, пока виртуальный шард их диалога
# переносится на другой узел. После переноса проверяем, что ни одно
# подтверждённое сообщение не потерялось и не задублировалось.
#
# Нужны curl, jq и docker compose (скрипт смотрит в шарды через psql).
set -uo pipefail

BASE_URL="${BASE_URL:-http://localhost:8080}"
PROJECT="${PROJECT:-social-replication}"
MESSAGES="${MESSAGES:-150}"

BODY_FILE=$(mktemp)
trap 'rm -f "$BODY_FILE"' EXIT

LAST_CODE=""
FAILS=0
pass() { printf '  ok   %s\n' "$*"; }
fail() { printf '  FAIL %s\n' "$*"; FAILS=$((FAILS + 1)); }
section() { printf '\n== %s ==\n' "$*"; }
check() { if [ "$1" = "$2" ]; then pass "$3"; else fail "$3 (got '$1', want '$2')"; fi; }

http() { # method path token [body] -> sets LAST_CODE, body goes to BODY_FILE
	local method=$1 path=$2 token=${3:-} body=${4:-}
	local args=(-sS -o "$BODY_FILE" -w '%{http_code}' -X "$method" "$BASE_URL$path")
	if [ -n "$token" ]; then args+=(-H "Authorization: Bearer $token"); fi
	if [ -n "$body" ]; then args+=(-H "Content-Type: application/json" -d "$body"); fi
	LAST_CODE=$(curl "${args[@]}")
}

register() { # username -> id
	http POST /user/register "" "{\"username\":\"$1\",\"password\":\"secret123\",\"first_name\":\"R\",\"last_name\":\"S\",\"birth_date\":\"1990-01-01\",\"gender\":\"other\",\"interests\":[],\"city\":\"M\"}"
	if [ "$LAST_CODE" != "201" ]; then
		echo "register $1 failed: $LAST_CODE $(cat "$BODY_FILE")" >&2
		exit 1
	fi
	jq -r .id <"$BODY_FILE"
}

login() { # username -> token
	http POST /login "" "{\"username\":\"$1\",\"password\":\"secret123\"}"
	if [ "$LAST_CODE" != "200" ]; then
		echo "login $1 failed: $LAST_CODE $(cat "$BODY_FILE")" >&2
		exit 1
	fi
	jq -r .token <"$BODY_FILE"
}

psql_shard() { # service sql
	docker compose -p "$PROJECT" exec -T "$1" psql -U social -d social -tAc "$2"
}

suffix="$(date +%s)$RANDOM"
alice="resh_a_$suffix"
bob="resh_b_$suffix"

section "users"
alice_id=$(register "$alice")
alice_token=$(login "$alice")
bob_id=$(register "$bob")
bob_token=$(login "$bob")
pass "alice=$alice_id bob=$bob_id"

section "warm-up messages"
for i in $(seq 1 5); do
	http POST "/dialog/$bob_id/send" "$alice_token" "{\"text\":\"warm $i\"}"
done
http GET "/dialog/$bob_id/list" "$alice_token"
check "$(jq 'length' <"$BODY_FILE")" 5 "dialog has five messages before the move"

section "locate the virtual shard"
vshard=""
from_server=""
for n in 1 2 3; do
	v=$(psql_shard "pg-dialog-$n" "SELECT virtual_shard FROM dialog_messages WHERE user_lo=$alice_id AND user_hi=$bob_id LIMIT 1;")
	if [ -n "$v" ]; then
		vshard="$v"
		from_server="pg-dialog-$n"
	fi
done
if [ -z "$vshard" ]; then
	fail "could not find the dialog on any shard"
	printf '\nFAILED\n'
	exit 1
fi
from_node="$from_server:5432"
case "$from_server" in
	pg-dialog-1) to_server="pg-dialog-2" ;;
	pg-dialog-2) to_server="pg-dialog-3" ;;
	*) to_server="pg-dialog-1" ;;
esac
to_node="$to_server:5432"
pass "dialog lives on virtual shard $vshard ($from_node) -> $to_node"

section "move the shard while messages keep arriving"
sent_file=$(mktemp)
(
	for i in $(seq 1 "$MESSAGES"); do
		http POST "/dialog/$bob_id/send" "$alice_token" "{\"text\":\"live $i\"}"
		if [ "$LAST_CODE" = "200" ]; then echo "$i" >>"$sent_file"; fi
	done
) &
writer_pid=$!

sleep 1
docker compose -p "$PROJECT" --profile admin run --rm dialogreshard \
	-from "$from_node" -to "$to_node" -shards "$vshard" -batch 200 -settle 6s 2>&1 |
	tail -6

wait "$writer_pid"
acked=$(wc -l <"$sent_file" | tr -d ' ')
pass "accepted $acked live messages during the move"
rm -f "$sent_file"

section "no message lost, none duplicated"
http GET "/dialog/$bob_id/list" "$alice_token"
check "$(jq 'length' <"$BODY_FILE")" "$((5 + acked))" \
	"the dialog contains every acknowledged message exactly once"

distinct=$(jq -r '.[].text' <"$BODY_FILE" | sort -u | wc -l | tr -d ' ')
check "$distinct" "$((5 + acked))" "all message texts are distinct"

section "the data really moved"
src_rows=$(psql_shard "$from_server" "SELECT count(*) FROM dialog_messages WHERE virtual_shard=$vshard;")
dst_rows=$(psql_shard "$to_server" "SELECT count(*) FROM dialog_messages WHERE virtual_shard=$vshard;")
check "$src_rows" 0 "source shard no longer holds virtual shard $vshard"
if [ "${dst_rows:-0}" -gt 0 ]; then
	pass "target shard holds $dst_rows rows of virtual shard $vshard"
else
	fail "target shard is empty for virtual shard $vshard"
fi

section "the directory points at the new node"
http GET /admin/dialog/shards "$alice_token"
check "$(jq -r --argjson v "$vshard" '.status.moving_virtual_shards // [] | map(select(. == $v)) | length' <"$BODY_FILE")" 0 \
	"no move is left in progress"
check "$(jq -r '.status.physical_shards | length' <"$BODY_FILE")" 3 \
	"all three nodes are still registered"

section "the reverse path still works after the move"
http POST "/dialog/$alice_id/send" "$bob_token" '{"text":"after move"}'
check "$LAST_CODE" 200 "the other participant can still send"
http GET "/dialog/$bob_id/list" "$alice_token"
check "$(jq -r '.[-1].text' <"$BODY_FILE")" "after move" "the new message is delivered"

printf '\n'
if [ "$FAILS" -gt 0 ]; then
	printf 'FAILED: %d check(s)\n' "$FAILS"
	exit 1
fi
printf 'OK: all checks passed\n'
