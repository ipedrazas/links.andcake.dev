#!/bin/sh
# Runs on the server, from the directory this file is in.
#
#   ./deploy.sh TAG    switch to the image with that tag (a commit id)
#   ./deploy.sh        start again with the version already chosen
#
# It pulls the image, applies database migrations, restarts what changed and
# waits until the app says it is healthy. If anything fails it stops there
# and says so; the old containers keep running until they are replaced.
set -eu
cd "$(dirname "$0")"

if [ ! -f .env ]; then
	echo "deploy: there is no .env here; copy .env.example and fill it in" >&2
	exit 1
fi
if [ $# -ge 1 ]; then
	case "$1" in *[!A-Za-z0-9._-]*)
		echo "deploy: that does not look like an image tag" >&2
		exit 2
		;;
	esac
	echo "IMAGE_TAG=$1" >release.env
fi
[ -f release.env ] || echo "IMAGE_TAG=latest" >release.env

compose() { docker compose --env-file .env --env-file release.env "$@"; }

echo "deploy: $(cat release.env)"
compose pull --quiet --ignore-buildable
compose build --quiet backup
compose up --detach --wait postgres
compose run --rm migrate
compose up --detach --remove-orphans --wait
compose exec -T server server -healthcheck
echo "deploy: done; the app is healthy"
