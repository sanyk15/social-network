#!/usr/bin/env bash
# Сравнение пропускной способности записи диалогов: 1 физический шард против 3.
#
#   docker compose up -d --build
#   docker compose --profile seed run --rm seed     # 1M пользователей
#   load/run_dialog_bench.sh
#
# Сценарий переключает карту шардов между «всё на pg-dialog-1» и равномерным
# распределением по трём узлам, перезапускает приложение с соответствующим
# DIALOG_SHARD_URLS и прогоняет k6. Между прогонами данные шардов очищаются,
# чтобы узлы не накапливали историю.
set -uo pipefail

BASE_URL="${BASE_URL:-http://localhost:8080}"
PROJECT="${PROJECT:-social-replication}"
VUS="${VUS:-50}"
DURATION="${DURATION:-20s}"
RUNS="${RUNS:-3}"
OUT="${OUT:-../reports/dialogs/bench/results}"

mkdir -p "$OUT"

psql_master() { docker compose -p "$PROJECT" exec -T pg-master psql -U social -d social -tAc "$1"; }

truncate_shards() {
	for n in 1 2 3; do
		docker compose -p "$PROJECT" exec -T "pg-dialog-$n" \
			psql -U social -d social -q -c 'TRUNCATE dialog_messages' >/dev/null
	done
}

# round-robin mapping, matching how an empty map is seeded
balance_map() {
	psql_master "UPDATE dialog_shard_map SET node = CASE virtual_shard % 3
	    WHEN 0 THEN 'pg-dialog-1:5432'
	    WHEN 1 THEN 'pg-dialog-2:5432'
	    ELSE 'pg-dialog-3:5432' END,
	    target_node = NULL, state = 'ready';" >/dev/null
}

single_map() {
	psql_master "UPDATE dialog_shard_map SET node = 'pg-dialog-1:5432',
	    target_node = NULL, state = 'ready';" >/dev/null
}

restart_app() { # shard urls
	DIALOG_SHARD_URLS="$1" docker compose -p "$PROJECT" up -d app >/dev/null
	for _ in $(seq 1 60); do
		if curl -sf "$BASE_URL/readyz" >/dev/null 2>&1; then return 0; fi
		sleep 1
	done
	echo "app did not become ready" >&2
	return 1
}

THREE="postgres://social:social@pg-dialog-1:5432/social?sslmode=disable,postgres://social:social@pg-dialog-2:5432/social?sslmode=disable,postgres://social:social@pg-dialog-3:5432/social?sslmode=disable"
ONE="postgres://social:social@pg-dialog-1:5432/social?sslmode=disable"

run_level() { # label
	local label=$1
	for r in $(seq 1 "$RUNS"); do
		echo "  run $r/$RUNS"
		k6 run -e VUS="$VUS" -e DURATION="$DURATION" -e RAMP=5 \
			--quiet --summary-export "$OUT/${label}_run_$r.json" load/k6/dialog.js 2>&1 |
			grep -E "send_latency|send_ok" || true
	done
}

echo "== 3 physical shards =="
balance_map
truncate_shards
restart_app "$THREE"
k6 run -e VUS=5 -e DURATION=5s --quiet load/k6/dialog.js >/dev/null 2>&1 || true
truncate_shards
run_level three

echo "== 1 physical shard (baseline) =="
single_map
truncate_shards
restart_app "$ONE"
k6 run -e VUS=5 -e DURATION=5s --quiet load/k6/dialog.js >/dev/null 2>&1 || true
truncate_shards
run_level one

# Restore the balanced topology.
balance_map
restart_app "$THREE"

echo
echo "results: $OUT"
