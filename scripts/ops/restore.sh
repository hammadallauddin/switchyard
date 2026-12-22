#!/bin/sh
# Restore a backup made by scripts/ops/backup.sh into the local stack's
# PostgreSQL database, replacing what is there: every object in the dump is
# dropped and recreated, in one transaction, so a failed restore changes
# nothing. Stop the service first (docker compose stop switchyard) so no
# request writes in the middle, and start it again after.
#
# Usage: scripts/ops/restore.sh backups/switchyard-20261222T090000Z.dump
# Env:   DB (default switchyard), COMPOSE_FILE (default deploy/compose.yaml)
set -eu

if [ $# -ne 1 ] || [ ! -s "$1" ]; then
	echo "usage: $0 <backup file>" >&2
	exit 2
fi
db=${DB:-switchyard}
compose_file=${COMPOSE_FILE:-deploy/compose.yaml}

docker compose -f "$compose_file" exec -T postgres \
	pg_restore --clean --if-exists --single-transaction --exit-on-error \
	--username="$db" --dbname="$db" < "$1"
echo "restored $1 into $db"
