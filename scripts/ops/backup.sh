#!/bin/sh
# Back up the local stack's PostgreSQL database (teams, keys, audit log,
# outbox and the ledger) to backups/<db>-<UTC time>.dump, in pg_dump's
# custom format: compressed, and restorable table by table with
# scripts/ops/restore.sh.
#
# Usage: scripts/ops/backup.sh            (the stack must be up: make up)
# Env:   DB (default switchyard), COMPOSE_FILE (default deploy/compose.yaml)
set -eu

db=${DB:-switchyard}
compose_file=${COMPOSE_FILE:-deploy/compose.yaml}
stamp=$(date -u +%Y%m%dT%H%M%SZ)
out="backups/${db}-${stamp}.dump"

mkdir -p backups
# pg_dump runs inside the postgres container, as the database's owner, over
# its local socket: no password leaves the container. Written to a partial
# file first, so a failed dump never looks like a good one.
docker compose -f "$compose_file" exec -T postgres \
	pg_dump --format=custom --username="$db" --dbname="$db" > "$out.partial"
mv "$out.partial" "$out"
echo "backed up $db to $out ($(wc -c < "$out" | tr -d ' ') bytes)"
