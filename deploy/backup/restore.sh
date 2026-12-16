#!/bin/sh
# Restores a backup into a database.
#
#   restore.sh                 list the backups there are
#   restore.sh latest NAME     restore the newest backup into database NAME
#   restore.sh FILE NAME       restore the backup called FILE
#
# NAME is created if it does not exist. Whatever is in it already is
# replaced, so to restore over the live database, stop the server and the
# worker first.
set -eu

: "${BACKUP_BUCKET:?BACKUP_BUCKET is not set}"
: "${S3_ENDPOINT:?S3_ENDPOINT is not set}"
prefix="s3://$BACKUP_BUCKET/postgres/"

s3() { aws --endpoint-url "$S3_ENDPOINT" s3 "$@"; }

backups() { s3 ls "$prefix" | awk '{print $4}' | grep '^links-.*\.dump$' | sort; }

if [ $# -eq 0 ]; then
	backups
	exit 0
fi
if [ $# -ne 2 ]; then
	echo "usage: restore.sh [latest|FILE] DATABASE" >&2
	exit 2
fi

name="$1"
target="$2"
if [ "$name" = "latest" ]; then
	name="$(backups | tail -n 1)"
	if [ -z "$name" ]; then
		echo "restore: there are no backups in $prefix" >&2
		exit 1
	fi
fi
case "$target" in *[!a-z0-9_]*)
	echo "restore: the database name may only have lowercase letters, digits and _" >&2
	exit 2
	;;
esac

file="/tmp/$name"
s3 cp --only-show-errors "$prefix$name" "$file"

if [ "$(psql -d postgres -Atc "SELECT count(*) FROM pg_database WHERE datname = '$target'")" = "0" ]; then
	psql -d postgres -qc "CREATE DATABASE $target"
fi
pg_restore --clean --if-exists --no-owner --no-acl --exit-on-error --dbname="$target" "$file"
rm -f "$file"
echo "restore: $name is now in database $target"
