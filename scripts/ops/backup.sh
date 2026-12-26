#!/bin/sh
# Back up the local stack's service databases to
# backups/<database>-<UTC time>.dump, in pg_dump's custom format:
# compressed, and restorable table by table with scripts/ops/restore.sh.
# team_manager holds teams, keys, the audit log and the outbox;
# usage_ledger the usage events and their daily totals.
#
# Usage: scripts/ops/backup.sh            (the stack must be up: make up)
# Env:   DATABASES (default "team_manager usage_ledger"),
#        COMPOSE_FILE (default deploy/compose.yaml)
set -eu

databases=${DATABASES:-team_manager usage_ledger}
compose_file=${COMPOSE_FILE:-deploy/compose.yaml}
stamp=$(date -u +%Y%m%dT%H%M%SZ)

mkdir -p backups
for db in $databases; do
	out="backups/${db}-${stamp}.dump"
	# pg_dump runs inside the postgres container, as the database's owner,
	# over its local socket: no password leaves the container. Written to a
	# partial file first, so a failed dump never looks like a good one.
	docker compose -f "$compose_file" exec -T postgres \
		pg_dump --format=custom --username="$db" --dbname="$db" > "$out.partial"
	mv "$out.partial" "$out"
	echo "backed up $db to $out ($(wc -c < "$out" | tr -d ' ') bytes)"
done
