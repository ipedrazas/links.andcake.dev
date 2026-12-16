# pg_dump of the same major version as the server, plus an S3 client.
FROM postgres:18-alpine
RUN apk add --no-cache aws-cli
COPY backup.sh restore.sh verify.sh /usr/local/bin/
RUN chmod +x /usr/local/bin/backup.sh /usr/local/bin/restore.sh /usr/local/bin/verify.sh
USER postgres
ENTRYPOINT ["backup.sh"]
