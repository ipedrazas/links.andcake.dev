#!/bin/sh
# Dumps the database to object storage: once a day with no argument, or
# just once with the argument "once". Connection settings come from the
# usual PG* and AWS_* variables, plus S3_ENDPOINT and BACKUP_BUCKET.
set -eu

: "${BACKUP_BUCKET:?BACKUP_BUCKET is not set}"
: "${S3_ENDPOINT:?S3_ENDPOINT is not set}"
keep_days="${BACKUP_KEEP_DAYS:-30}"
interval="${BACKUP_INTERVAL_SECONDS:-86400}"
prefix="s3://$BACKUP_BUCKET/postgres/"

s3() { aws --endpoint-url "$S3_ENDPOINT" s3 "$@"; }

backup() {
	stamp="$(date -u +%Y%m%dT%H%M%SZ)"
	file="/tmp/links-$stamp.dump"
	pg_dump --format=custom --no-owner --no-acl --file="$file"
	s3 cp --only-show-errors "$file" "$prefix$(basename "$file")"
	echo "backup: stored $(basename "$file") ($(wc -c <"$file") bytes)"
	rm -f "$file"
}

# Names sort by date, so anything that sorts before the cutoff is older.
prune() {
	cutoff="links-$(date -u -d "@$(($(date +%s) - keep_days * 86400))" +%Y%m%dT%H%M%SZ).dump"
	s3 ls "$prefix" | awk '{print $4}' | while read -r name; do
		case "$name" in links-*.dump) ;; *) continue ;; esac
		if [ "$(printf '%s\n%s\n' "$name" "$cutoff" | sort | head -n 1)" = "$name" ] && [ "$name" != "$cutoff" ]; then
			s3 rm --only-show-errors "$prefix$name"
			echo "backup: deleted $name, older than $keep_days days"
		fi
	done
}

if [ "${1:-}" = "once" ]; then
	backup
	prune
	exit 0
fi

while true; do
	# A failed backup must not stop the next one from being tried.
	if backup; then
		prune || echo "backup: could not delete old backups" >&2
	else
		echo "backup: FAILED" >&2
	fi
	sleep "$interval"
done
