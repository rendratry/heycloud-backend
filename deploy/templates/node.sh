# Runs on a VPS node through "sh -s". Usage: node.sh <command> <id> [args]
# Needs Docker with the compose plugin, and write access to /opt/heycloud.
#
# Exit codes 20 to 24 are problems the client can solve; ssh.go explains them.
set -eu

ROOT=/opt/heycloud
CADDY=heycloud-caddy
CMD=$1
ID=${2:-0}
DIR=$ROOT/sites/$ID
CONF=$ROOT/caddy/sites/$ID.caddy

compose() { docker compose --ansi never --progress plain -f "$DIR/compose.yml" "$@" 2>&1; }

reload_caddy() { docker exec "$CADDY" caddy reload --config /etc/caddy/Caddyfile 2>&1; }

# Serializes work on the shared Caddy. Parallel first deployments would
# otherwise both try to install it.
lock() { exec 9>"$ROOT/caddy/.lock"; flock 9; }
unlock() { flock -u 9; }

ensure_caddy() {
  lock
  if ! docker inspect "$CADDY" >/dev/null 2>&1; then
    echo "installing Caddy on this node"
    docker run -d --name "$CADDY" --restart unless-stopped \
      -p 80:80 -p 443:443 -p 443:443/udp \
      -v "$ROOT/caddy:/etc/caddy" -v heycloud-caddy-data:/data caddy:2-alpine
  fi
  docker start "$CADDY" >/dev/null
  unlock
}

ensure_network() {
  docker network inspect "hc-net-$ID" >/dev/null 2>&1 || docker network create --subnet "$1" "hc-net-$ID" >/dev/null
  # Fails when already connected, which is fine; wait_ready catches real problems.
  docker network connect "hc-net-$ID" "$CADDY" 2>/dev/null || true
}

has_db() { grep -q "container_name: hc-db-$ID\$" "$DIR/compose.yml"; }

# Runs a command and passes its output on to the client, line by line.
shown() {
  { s=0; "$@" 2>&1 || s=$?; echo "$s" >"$DIR/.status"; } | sed -u 's/^/@client /'
  s=$(cat "$DIR/.status")
  rm -f "$DIR/.status"
  return "$s"
}

# The image opens TCP only after its first-run setup, so a ping over TCP means
# the database and the login exist.
start_db() {
  # Only the first time: a restart must not depend on Docker Hub, or upgrade.
  docker image inspect mysql:8.4 >/dev/null 2>&1 || compose pull --quiet db
  compose up -d --no-deps db
  n=0
  until docker exec "hc-db-$ID" sh -c 'MYSQL_PWD=$MYSQL_PASSWORD exec mysqladmin ping -h127.0.0.1 -u"$MYSQL_USER" --silent' >/dev/null 2>&1; do
    n=$((n + 1))
    if [ "$n" -ge 120 ]; then
      echo "the database did not start in time; last output:"
      docker logs --tail 30 "hc-db-$ID" 2>&1 || true
      return 1
    fi
    sleep 1
  done
}

# SQL as root, from stdin. The password never leaves the container.
db_sql() { docker exec -i "hc-db-$1" sh -c 'MYSQL_PWD=$MYSQL_ROOT_PASSWORD exec mysql -uroot -N'; }

# Every step checks its own result: "set -e" is off here, and a database must
# never be locked because measuring it failed.
db_check() { # <id> <limit mb>
  used=$(db_sql "$1" <<SQL
SET SESSION information_schema_stats_expiry = 0;
SELECT CEIL(COALESCE(SUM(data_length + index_length), 0) / 1048576) FROM information_schema.tables WHERE table_schema = 'app';
SQL
  ) || return 1
  case $used in '' | *[!0-9]*) return 1 ;; esac
  over=0
  [ "$used" -le "$2" ] || over=1
  locked=$(echo "SELECT Insert_priv = 'N' FROM mysql.db WHERE User = 'app' AND Db = 'app';" | db_sql "$1") || return 1
  if [ "$over" != "$locked" ]; then
    if [ "$over" = 1 ]; then
      # Reading and deleting stay possible, so the client can make room.
      echo "REVOKE ALL ON app.* FROM 'app'@'%'; GRANT SELECT, DELETE, DROP ON app.* TO 'app'@'%';" | db_sql "$1" || return 1
    else
      echo "GRANT ALL ON app.* TO 'app'@'%';" | db_sql "$1" || return 1
    fi
    # Open connections keep their old rights until they reconnect.
    for c in $(echo "SELECT id FROM information_schema.processlist WHERE user = 'app';" | db_sql "$1"); do
      echo "KILL $c;" | db_sql "$1" 2>/dev/null || true
    done
  fi
  echo "db $1 $used $over"
}

clone() { # <git url> <target folder in $DIR>
  rm -rf "$DIR/$2"
  shown docker run --rm --user "$(id -u):$(id -g)" -e HOME=/tmp -e GIT_TERMINAL_PROMPT=0 -v "$DIR:/out" \
    alpine/git clone --quiet --depth 1 -- "$1" "/out/$2" || exit 21
  rm -rf "$DIR/$2/.git"
}

wait_ready() {
  n=0
  until docker exec "$CADDY" nc -z -w 2 "hc-site-$ID" "$1" >/dev/null 2>&1; do
    n=$((n + 1))
    if [ "$n" -ge 90 ]; then
      echo "the container did not open port $1 in time"
      shown docker logs --tail 50 "hc-site-$ID" || true
      exit 23
    fi
    sleep 1
  done
}

# Swaps in the uploaded config, and puts the old one back if Caddy rejects it,
# so one bad site can never block the others on the node.
activate_config() {
  lock
  [ -f "$CONF" ] && cp "$CONF" "$CONF.bak"
  mv "$CONF.new" "$CONF"
  if ! docker exec "$CADDY" caddy validate --config /etc/caddy/Caddyfile >/tmp/hc-caddy-$ID.log 2>&1; then
    cat "/tmp/hc-caddy-$ID.log"
    if [ -f "$CONF.bak" ]; then mv "$CONF.bak" "$CONF"; else rm -f "$CONF"; fi
    return 1
  fi
  rm -f "$CONF.bak" "/tmp/hc-caddy-$ID.log"
  reload_caddy
  unlock
}

case $CMD in
  probe)
    echo "cpu=$(nproc)"
    awk '/^MemTotal/{t=$2} /^MemAvailable/{a=$2} END{printf "ram_total=%d\nram_used=%d\n", t/1024, (t-a)/1024}' /proc/meminfo
    df -Pk / | awk 'NR==2{printf "disk_total=%d\ndisk_used=%d\n", $2/1048576, $3/1048576}'
    if docker compose version >/dev/null 2>&1; then
      echo "docker=$(docker version --format '{{.Server.Version}}' 2>/dev/null || true)"
    fi
    if [ "$(docker inspect -f '{{.State.Running}}' "$CADDY" 2>/dev/null)" = true ]; then echo "caddy=1"; fi
    ;;
  provision) # <id> <subnet> <port> <image|files|build> <git url or empty>
    ensure_caddy
    ensure_network "$3"
    case $5 in
      files)
        if [ -n "$6" ]; then
          clone "$6" public.new
          rm -rf "$DIR/public"
          mv "$DIR/public.new" "$DIR/public"
        fi
        compose pull --quiet web
        ;;
      build)
        clone "$6" src
        [ -f "$DIR/src/Dockerfile" ] && [ ! -L "$DIR/src/Dockerfile" ] || exit 20
        # The running version stays up until the new image is ready.
        shown docker build --progress plain --label "hc-site=$ID" -t "hc-app-$ID" "$DIR/src" || exit 22
        rm -rf "$DIR/src"
        ;;
      *) shown compose pull --quiet web || exit 24 ;;
    esac
    if has_db; then start_db; fi
    compose up -d --no-deps --force-recreate --remove-orphans web
    wait_ready "$4"
    activate_config
    if [ "$5" = build ]; then
      docker image prune -f --filter "label=hc-site=$ID" >/dev/null 2>&1 || true
      docker builder prune -f --filter until=72h >/dev/null 2>&1 || true
    fi
    ;;
  restart) # <id> <port>
    if has_db; then
      compose restart db
      start_db
    fi
    compose restart --no-deps web
    wait_ready "$3"
    ;;
  suspend)
    activate_config
    compose stop
    ;;
  unsuspend) # <id> <port>
    if has_db; then start_db; fi
    compose start web
    wait_ready "$3"
    activate_config
    ;;
  teardown)
    rm -f "$CONF" "$CONF.new"
    reload_caddy || true
    [ -f "$DIR/compose.yml" ] && compose down --volumes
    docker network disconnect "hc-net-$ID" "$CADDY" 2>/dev/null || true
    docker network rm "hc-net-$ID" >/dev/null 2>&1 || true
    docker image rm -f "hc-app-$ID" >/dev/null 2>&1 || true
    rm -rf "$DIR"
    ;;
  db-start) # <id> <subnet>
    ensure_caddy
    ensure_network "$3"
    start_db
    ;;
  db-export) # <id>, writes the dump to stdout
    start_db >&2
    # No writes may happen after the copy starts.
    compose stop web >&2
    docker exec "hc-db-$ID" sh -c 'MYSQL_PWD=$MYSQL_ROOT_PASSWORD exec mysqldump -uroot --single-transaction --routines --events --triggers --set-gtid-purged=OFF app'
    ;;
  db-import) # <id>, reads the dump from stdin
    compose stop web >&2 || true
    { echo "DROP DATABASE IF EXISTS app; CREATE DATABASE app; USE app;"; cat; } | db_sql "$ID"
    ;;
  web-start) # <id>
    compose start web
    ;;
  db-check) # <id>:<limit mb> ...
    shift
    for pair in "$@"; do
      # A subshell, so one broken database does not hide the others.
      (db_check "${pair%%:*}" "${pair##*:}") || echo "db ${pair%%:*} could not be measured"
    done
    ;;
  *)
    echo "unknown command: $CMD"
    exit 64
    ;;
esac
