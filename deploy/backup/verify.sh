#!/bin/sh
# Compares a restored database with the one it is a backup of: the same
# tables, with the same number of rows in each.
#
#   verify.sh SOURCE RESTORED
#
# Run it straight after a backup and restore, before the source has had
# time to change; rows added in between show up as differences.
set -eu

if [ $# -ne 2 ]; then
	echo "usage: verify.sh SOURCE RESTORED" >&2
	exit 2
fi

tables() {
	psql -d "$1" -Atc "SELECT schemaname || '.' || tablename FROM pg_tables
		WHERE schemaname NOT IN ('pg_catalog', 'information_schema') ORDER BY 1"
}

counts() {
	for table in $(tables "$1"); do
		echo "$table $(psql -d "$1" -Atc "SELECT count(*) FROM $table")"
	done
}

counts "$1" >/tmp/source.counts
counts "$2" >/tmp/restored.counts
if ! diff /tmp/source.counts /tmp/restored.counts; then
	echo "verify: $2 differs from $1 (lines above: < source, > restored)" >&2
	exit 1
fi
echo "verify: $2 has the same $(wc -l </tmp/source.counts | tr -d ' ') tables and row counts as $1"
