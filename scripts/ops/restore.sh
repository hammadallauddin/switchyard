#!/bin/sh
# Restore a backup made by scripts/ops/backup.sh into its database in the
# local stack, replacing what is there: every object in the dump is dropped
# and recreated, in one transaction, so a failed restore changes nothing.
# The database is the one the file is named after. Stop the service that
# owns it first (docker compose -f deploy/compose.yaml stop team-manager, or
# usage-ledger) so no request writes in the middle, and start it again after.
#
# Usage: scripts/ops/restore.sh backups/team_manager-20261222T090000Z.dump
# Env:   COMPOSE_FILE (default deploy/compose.yaml)
set -eu

if [ $# -ne 1 ] || [ ! -s "$1" ]; then
	echo "usage: $0 <backup file>" >&2
	exit 2
fi
db=$(basename "$1" | sed 's/-[0-9TZ]*\.dump$//')
case $db in
team_manager | usage_ledger) ;;
*)
	echo "$0: $1 is not named <team_manager|usage_ledger>-<time>.dump" >&2
	exit 2
	;;
esac
compose_file=${COMPOSE_FILE:-deploy/compose.yaml}

docker compose -f "$compose_file" exec -T postgres \
	pg_restore --clean --if-exists --single-transaction --exit-on-error \
	--username="$db" --dbname="$db" < "$1"
echo "restored $1 into $db"
