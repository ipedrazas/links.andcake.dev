# Deploying

The app runs on one server with Docker Compose. Caddy answers on ports 80
and 443 for two domains and gets their certificates by itself; nothing else
is reachable from outside.

| File | What it is |
| --- | --- |
| `deploy/compose.yaml` | The production stack |
| `deploy/Caddyfile` | The two sites |
| `deploy/.env.example` | The settings the server needs, without values |
| `deploy/deploy.sh` | Runs on the server: pull, migrate, restart, check |
| `deploy/backup/` | The image that backs the database up, with restore and verify scripts |
| `.github/workflows/deploy.yml` | Copies `deploy/` to the server and runs `deploy.sh` |

## What you need before the first deploy

1. **A server** with Docker and the Compose plugin, ports 80 and 443 open
   (443 on UDP too, for HTTP/3), and a user that may run Docker. 2 GB of
   memory is a sensible floor: Chrome runs here.
2. **DNS.** `A` (and `AAAA`, if the server has IPv6) records for both names
   pointing at the server:
   - `links.andcake.dev`, the app
   - `snap.hiddenfield.dev`, snapshots

   Caddy cannot get certificates until these resolve.
3. **Tigris.** Two private buckets, one for snapshots and one for database
   backups, and an access key that can read and write both.
4. **Resend.** `andcake.dev` (or whichever domain `MAIL_FROM` uses) verified
   as a sending domain, and an API key that may send.
5. **The image.** CI publishes `ghcr.io/ipedrazas/links.andcake.dev` on every
   push to `main`, tagged with the commit id and `latest`. If the package is
   private, sign the server in once, with a token that has `read:packages`:

   ```sh
   docker login ghcr.io -u <github user>
   ```

## Setting the server up

```sh
sudo mkdir -p /opt/links && sudo chown "$USER" /opt/links
```

Copy `deploy/.env.example` to `/opt/links/.env`, fill it in, and
`chmod 600 /opt/links/.env`. Generate the two secrets on the server:

```sh
openssl rand -hex 24   # POSTGRES_PASSWORD
openssl rand -hex 32   # SNAPSHOT_TOKEN_KEY
```

`POSTGRES_PASSWORD` is only read when the database is first created.
Changing it later in `.env` alone locks the app out; change it in Postgres
too.

## Setting GitHub up

In the repository's settings, create an environment called `production`
and add yourself under **Required reviewers**. That is the manual approval:
the deploy job waits until a reviewer approves it.

In that environment add:

| Kind | Name | Value |
| --- | --- | --- |
| Secret | `DEPLOY_HOST` | The server's address |
| Secret | `DEPLOY_USER` | The user to sign in as |
| Secret | `DEPLOY_SSH_KEY` | A private key made for deploys only (`ssh-keygen -t ed25519 -f deploy_key -N ''`); put its public half in that user's `~/.ssh/authorized_keys` |
| Secret | `DEPLOY_KNOWN_HOSTS` | The output of `ssh-keyscan <server address>`, after checking it against the server's real key |
| Variable | `APP_DOMAIN` | `links.andcake.dev` |
| Variable | `DEPLOY_PATH` | Only if not `/opt/links` |

## Deploying

Run the **Deploy** workflow from the Actions tab, on `main`. Leave the tag
empty to deploy the commit at the tip of `main`, or give the full commit id
of an earlier one to go back to it. The image for a commit exists once CI
has finished on `main` for it.

The workflow copies `deploy/` to the server (never `.env`), then runs
`deploy.sh <tag>` there, which:

1. pulls the image and builds the small backup image;
2. starts Postgres if it is not running and applies migrations;
3. replaces the containers that changed and waits until they are healthy;
4. asks the server's own health check.

Then the workflow fetches `https://links.andcake.dev/healthz` from outside.

By hand, on the server, the same thing is:

```sh
cd /opt/links && ./deploy.sh <tag>
```

`./deploy.sh` with no tag restarts whatever version was last chosen (it is
remembered in `release.env`).

Migrations run before the new code starts, while the old code is still
serving. A migration must therefore leave the previous version working:
add first, remove in a later release.

### After the first deploy

- Open <https://links.andcake.dev>, start a review of a real page with your
  own address, and follow the emailed link. This proves DNS, certificates,
  Resend, Tigris and the capture browser in one go.
- Run a backup and a restore drill (below).

## Backups

The `backup` service dumps the database to
`s3://$BACKUP_BUCKET/postgres/links-<UTC time>.dump` when it starts and
every 24 hours after, and deletes dumps older than `BACKUP_KEEP_DAYS`
(30 by default). Snapshots themselves live in Tigris, not in the database,
and are not part of this.

All commands below run on the server, in `/opt/links`. `dc` stands for
`docker compose --env-file .env --env-file release.env`.

```sh
dc logs backup                                   # did the last one work?
dc run --rm backup once                          # back up now
dc run --rm --entrypoint restore.sh backup       # list the backups
```

### Restore drill

Do this once after the first deploy, and again whenever the backup setup
changes. It restores the newest backup into a scratch database beside the
live one and compares the two. It does not touch the live database.

```sh
dc run --rm backup once
dc run --rm --entrypoint restore.sh backup latest links_restore_drill
dc run --rm --entrypoint verify.sh  backup links links_restore_drill
dc run --rm --entrypoint psql       backup -d postgres -c 'DROP DATABASE links_restore_drill'
```

`verify.sh` compares row counts table by table. A row or two of difference
in `river_job` or `sessions` means someone used the app between the backup
and the check, not that the backup is bad.

`task backup:drill` runs the same drill against the local development
stack.

### Restoring for real

This replaces what is in the live database.

```sh
dc stop server worker
dc run --rm --entrypoint restore.sh backup latest links   # or a file name in place of latest
./deploy.sh
```

On a new server, set it up as above with the same `.env`, run
`dc up --detach --wait postgres`, restore, then `./deploy.sh <tag>`.

## Looking at it

```sh
dc ps
dc logs --since 1h server worker
dc logs caddy          # certificate problems show here
```
