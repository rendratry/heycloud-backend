# Runs in the container of a database that is reachable from the internet, before
# the image's own start script. Usage: db-start.sh <user of the server> <command>
set -eu
owner=$1
shift
mkdir -p /etc/hc-tls
cp /tls/server.crt /tls/server.key /etc/hc-tls/
# Only the server may read the key, or PostgreSQL refuses to start.
chmod 600 /etc/hc-tls/server.key
if [ "$owner" = postgres ]; then
  # "hostssl" turns away connections without encryption.
  cat >/etc/hc-tls/pg_hba.conf <<'HBA'
local   all all                trust
host    all all 127.0.0.1/32   scram-sha-256
hostssl all postgres 0.0.0.0/0 reject
hostssl all all 0.0.0.0/0      scram-sha-256
HBA
fi
chown -R "$owner" /etc/hc-tls
exec docker-entrypoint.sh "$@"
