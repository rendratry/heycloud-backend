# Runs on a VPS node through "sh -s". Usage: node.sh <command> <id> [args]
# "prepare" turns a fresh server into a node. Everything else needs Docker with
# the compose plugin, and write access to /opt/heycloud.
#
# Exit codes 20 to 27 are problems the client can solve, and 30 to 33 problems
# the superadmin can solve. ssh.go and setup.go explain them.
set -eu

ROOT=/opt/heycloud
CADDY=heycloud-caddy
CMD=$1
ID=${2:-0}
DIR=$ROOT/sites/$ID
CONF=$ROOT/caddy/sites/$ID.caddy

# "update" sets FILE while the new version is not the current one yet.
FILE=$DIR/compose.yml
compose() { docker compose --ansi never --progress plain -f "$FILE" "$@" 2>&1; }

reload_caddy() { docker exec "$CADDY" caddy reload --config /etc/caddy/Caddyfile 2>&1; }

# Serializes work on the shared Caddy. Parallel first deployments would
# otherwise both try to install it.
lock() { exec 9>"$ROOT/caddy/.lock"; flock 9; }
unlock() { flock -u 9; }

# Port 19180 serves metrics to this server only. See caddy_metrics.
run_caddy() {
  docker run -d --name "$CADDY" --restart unless-stopped \
    -p 80:80 -p 443:443 -p 443:443/udp -p 127.0.0.1:19180:9180 \
    -v "$ROOT/caddy:/etc/caddy" -v heycloud-caddy-data:/data caddy:2-alpine
}

ensure_caddy() {
  lock
  if ! docker inspect "$CADDY" >/dev/null 2>&1; then
    echo "installing Caddy on this node"
    run_caddy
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

# mysql, mariadb, postgresql or valkey. Files from before the choice have no
# marker and run MySQL.
db_engine() { # <id>
  engine=$(sed -n 's/^x-database: //p' "$ROOT/sites/$1/compose.yml")
  echo "${engine:-mysql}"
}

# The SQL images open TCP only after their first-run setup, so an answer over
# TCP means that setup is done.
db_answers() { # <id>
  case $(db_engine "$1") in
    postgresql) docker exec "hc-db-$1" pg_isready -q -h 127.0.0.1 -U postgres ;;
    valkey) [ "$(docker exec "hc-db-$1" sh -c 'REDISCLI_AUTH=$APP_PASSWORD valkey-cli ping')" = PONG ] ;;
    mariadb) docker exec "hc-db-$1" sh -c 'MYSQL_PWD=$MYSQL_PASSWORD exec mariadb-admin ping -h127.0.0.1 -u"$MYSQL_USER" --silent' ;;
    *) docker exec "hc-db-$1" sh -c 'MYSQL_PWD=$MYSQL_PASSWORD exec mysqladmin ping -h127.0.0.1 -u"$MYSQL_USER" --silent' ;;
  esac >/dev/null 2>&1
}

start_db() {
  # Pulls only a missing image: a restart must not depend on Docker Hub, or upgrade.
  compose up -d --no-deps --quiet-pull db
  n=0
  until db_answers "$ID"; do
    n=$((n + 1))
    if [ "$n" -ge 120 ]; then
      echo "the database did not start in time; last output:"
      docker logs --tail 30 "hc-db-$ID" 2>&1 || true
      return 1
    fi
    sleep 1
  done
  if [ "$(db_engine "$ID")" = postgresql ]; then setup_postgres; fi
}

# The image can only create a superuser, and the client must not be one.
setup_postgres() {
  docker exec -i "hc-db-$ID" sh -c 'exec psql -qAt -U postgres -v ON_ERROR_STOP=1 -v password="$APP_PASSWORD"' <<'SQL'
SELECT format('CREATE ROLE app LOGIN PASSWORD %L', :'password') WHERE NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'app') \gexec
SELECT 'CREATE ROLE hc_locked' WHERE NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'hc_locked') \gexec
SELECT 'CREATE DATABASE app OWNER app' WHERE NOT EXISTS (SELECT FROM pg_database WHERE datname = 'app') \gexec
REVOKE CONNECT ON DATABASE postgres, template1 FROM PUBLIC;
SQL
}

# SQL as root, from stdin. The password never leaves the container.
db_sql() { # <id>
  case $(db_engine "$1") in
    # pg_catalog only: a superuser must not call functions the client made.
    postgresql) docker exec -i -e PGOPTIONS="-c search_path=pg_catalog -c lock_timeout=20s" "hc-db-$1" psql -qAt -U postgres -v ON_ERROR_STOP=1 app ;;
    mariadb) docker exec -i "hc-db-$1" sh -c 'MYSQL_PWD=$MYSQL_ROOT_PASSWORD exec mariadb -uroot -N' ;;
    *) docker exec -i "hc-db-$1" sh -c 'MYSQL_PWD=$MYSQL_ROOT_PASSWORD exec mysql -uroot -N' ;;
  esac
}

# How each engine writes its data to stdout as a gzipped dump while it stays in
# use, and replaces its data with one from stdin. Moves and backups only depend
# on these two. bash, because a failed dump must not look like a short one.
db_dump() {
  case $(db_engine "$ID") in
    postgresql) dump='pg_dump -U postgres --no-owner --no-privileges app | gzip' ;;
    valkey) dump='f=$(mktemp); trap "rm -f $f" EXIT; REDISCLI_AUTH=$ROOT_PASSWORD valkey-cli --user root --rdb "$f" >&2 && valkey-check-rdb "$f" >&2 && gzip <"$f"' ;;
    mariadb) dump='MYSQL_PWD=$MYSQL_ROOT_PASSWORD mariadb-dump -uroot --single-transaction --routines --events --triggers --max-allowed-packet=1G app | gzip' ;;
    *) dump='MYSQL_PWD=$MYSQL_ROOT_PASSWORD mysqldump -uroot --single-transaction --routines --events --triggers --set-gtid-purged=OFF --max-allowed-packet=1G app | gzip' ;;
  esac
  docker exec "hc-db-$ID" bash -c "set -o pipefail; $dump"
}

db_load() {
  case $(db_engine "$ID") in
    # Loaded as the client's own user, so that it owns everything.
    postgresql) load='psql -q -U postgres -v ON_ERROR_STOP=1 -c "DROP DATABASE IF EXISTS app WITH (FORCE)" -c "CREATE DATABASE app OWNER app" &&
      gunzip | psql -q -U app -v ON_ERROR_STOP=1 app >/dev/null' ;;
    valkey)
      load_valkey
      return
      ;;
    mariadb) load='{ echo "DROP DATABASE IF EXISTS app; CREATE DATABASE app; USE app;"; gunzip; } | MYSQL_PWD=$MYSQL_ROOT_PASSWORD mariadb -uroot --max-allowed-packet=1G' ;;
    *) load='{ echo "DROP DATABASE IF EXISTS app; CREATE DATABASE app; USE app;"; gunzip; } | MYSQL_PWD=$MYSQL_ROOT_PASSWORD mysql -uroot --max-allowed-packet=1G' ;;
  esac
  docker exec -i "hc-db-$ID" bash -c "set -o pipefail; $load"
}

# The server reads files only when it starts. The dump becomes the first part of
# its append-only file, because it ignores any other file while it has none.
load_valkey() {
  docker exec -i "hc-db-$ID" bash -c 'gunzip >/data/new.rdb && valkey-check-rdb /data/new.rdb' >&2 || return 1
  {
    compose stop db &&
      compose run --rm --no-deps --entrypoint sh db -c 'set -e; cd /data; rm -rf appendonlydir; mkdir appendonlydir
        mv new.rdb appendonlydir/appendonly.aof.1.base.rdb
        echo "file appendonly.aof.1.base.rdb seq 1 type b" >appendonlydir/appendonly.aof.manifest' &&
      start_db
  } </dev/null >&2
}

# Every step checks its own result: "set -e" is off here, and a database must
# never be locked because measuring it failed.
db_check() { # <id> <limit mb>
  case $(db_engine "$1") in
    postgresql) used=$(postgres_used "$1") || return 1 ;;
    valkey) used=$(docker exec "hc-db-$1" sh -c 'REDISCLI_AUTH=$ROOT_PASSWORD valkey-cli --user root info memory' | tr -d '\r' |
      awk -F: '$1 == "used_memory" {printf "%d", ($2 + 1048575) / 1048576}') || return 1 ;;
    *)
      stats=""
      [ "$(db_engine "$1")" = mariadb ] || stats="SET SESSION information_schema_stats_expiry = 0;"
      used=$(db_sql "$1" <<SQL
$stats
SELECT CEIL(COALESCE(SUM(data_length + index_length), 0) / 1048576) FROM information_schema.tables WHERE table_schema = 'app';
SQL
      ) || return 1
      ;;
  esac
  case $used in '' | *[!0-9]*) return 1 ;; esac
  over=0
  [ "$used" -le "$2" ] || over=1
  case $(db_engine "$1") in
    valkey) limit_valkey "$1" "$2" || return 1 ;;
    postgresql) lock_postgres "$1" "$over" || return 1 ;;
    *) lock_mysql "$1" "$over" || return 1 ;;
  esac
  echo "db $1 $used $over"
}

# Valkey refuses writes over maxmemory by itself, and still reads and deletes.
# A negative limit means no writes at all: one byte, because 0 is unlimited.
limit_valkey() { # <id> <limit mb>
  max=${2}mb
  [ "$2" -ge 0 ] || max=1
  reply=$(docker exec "hc-db-$1" sh -c 'REDISCLI_AUTH=$ROOT_PASSWORD valkey-cli --user root config set maxmemory "$0"' "$max") || return 1
  [ "$reply" = OK ]
}

# A locked database allows reading and deleting, so the client can make room.
lock_mysql() { # <id> <0|1>
  locked=$(echo "SELECT Insert_priv = 'N' FROM mysql.db WHERE User = 'app' AND Db = 'app';" | db_sql "$1") || return 1
  [ "$2" != "$locked" ] || return 0
  if [ "$2" = 1 ]; then
    echo "REVOKE ALL ON app.* FROM 'app'@'%'; GRANT SELECT, DELETE, DROP ON app.* TO 'app'@'%';" | db_sql "$1" || return 1
  else
    echo "GRANT ALL ON app.* TO 'app'@'%';" | db_sql "$1" || return 1
  fi
  # Open connections keep their old rights until they reconnect.
  for c in $(echo "SELECT id FROM information_schema.processlist WHERE user = 'app';" | db_sql "$1"); do
    echo "KILL $c;" | db_sql "$1" 2>/dev/null || true
  done
}

postgres_locked() { echo "SELECT CASE pg_get_userbyid(datdba) WHEN 'app' THEN 0 ELSE 1 END FROM pg_database WHERE datname = 'app';" | db_sql "$1"; }

# Files do not shrink when rows are deleted, so reusable space counts as free.
# The rollback hides the extension from the client.
postgres_used() { # <id>
  locked=$(postgres_locked "$1") || return 1
  # Deleted rows only become free space after a vacuum.
  [ "$locked" = 0 ] || echo "VACUUM;" | db_sql "$1" || return 1
  db_sql "$1" <<'SQL'
BEGIN;
CREATE EXTENSION pg_freespacemap SCHEMA pg_catalog;
SELECT ceil((pg_database_size('app') - coalesce((SELECT sum(f.avail) FROM pg_class c, LATERAL pg_freespace(c.oid) f
  WHERE c.relkind IN ('r', 'i', 'm', 't') AND c.relpersistence <> 't'), 0)) / 1048576);
ROLLBACK;
SQL
}

# The owner of a table can always grant itself more rights, so a locked
# database belongs to another role.
lock_postgres() { # <id> <0|1>
  locked=$(postgres_locked "$1") || return 1
  [ "$2" != "$locked" ] || return 0
  if [ "$2" = 1 ]; then
    db_sql "$1" >/dev/null <<'SQL'
SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE usename = 'app';
BEGIN;
REASSIGN OWNED BY app TO hc_locked;
SELECT format('GRANT USAGE ON SCHEMA %1$I TO app; GRANT SELECT, DELETE, TRUNCATE, MAINTAIN ON ALL TABLES IN SCHEMA %1$I TO app', nspname)
  FROM pg_namespace WHERE nspname !~ '^pg_' AND nspname <> 'information_schema' \gexec
COMMIT;
SQL
  else
    db_sql "$1" >/dev/null <<'SQL'
SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE usename = 'app';
REASSIGN OWNED BY hc_locked TO app;
SQL
  fi
}

clone() { # <git url> <target folder in $DIR>
  rm -rf "$DIR/$2"
  shown docker run --rm --user "$(id -u):$(id -g)" -e HOME=/tmp -e GIT_TERMINAL_PROMPT=0 -v "$DIR:/out" \
    alpine/git clone --quiet --depth 1 -- "$1" "/out/$2" || exit 21
  docker run --rm --network none --user "$(id -u):$(id -g)" -v "$DIR:/out" alpine/git -C "/out/$2" rev-parse HEAD >"$DIR/version.new"
  rm -rf "$DIR/$2/.git"
}

# Builds run the client's code, so every build gets a BuildKit of its own. The
# one inside Docker has no limits, lets "FROM hc-app-<id>" read the images of
# other clients, and shares its cache mounts between them.
build_image() {
  builder=hc-build-$ID
  docker buildx rm -f "$builder" >/dev/null 2>&1 || true
  trap 'docker buildx rm -f "$builder" >/dev/null 2>&1 || true; rm -rf "$DIR/src" "$DIR/build.env"' EXIT
  trap 'exit 1' HUP INT PIPE TERM
  # Half of the server, and between 1 and 4 GB.
  mem=$(awk '/^MemTotal/{m = int($2 / 2048); if (m < 1024) m = 1024; if (m > 4096) m = 4096; print m}' /proc/meminfo)
  cores=$((($(nproc) + 1) / 2))
  quiet docker buildx create --name "$builder" --driver docker-container \
    --driver-opt "network=hc-net-$ID" --driver-opt "memory=${mem}m" --driver-opt "memory-swap=${mem}m" \
    --driver-opt "cpu-period=100000" --driver-opt "cpu-quota=$((cores * 100000))"
  quiet docker buildx inspect --bootstrap "$builder"
  quiet docker update --pids-limit 2048 "buildx_buildkit_${builder}0"
  secret=
  if [ -f "$DIR/build.env" ]; then secret="--secret id=env,src=$DIR/build.env"; fi
  s=0
  shown timeout -k 10 720 docker buildx build --builder "$builder" --load --provenance=false --progress plain $secret \
    --label "hc-site=$ID" -t "hc-app-$ID" "$DIR/src" || s=$?
  if [ "$s" = 124 ]; then echo "@client Dihentikan: proses build melebihi 12 menit."; fi
  if [ "$s" != 0 ]; then exit 22; fi
}

# Gets the image of an application: "image" pulls it, "build" makes it from the
# repository, or from the project that "unpack" left. Also notes which version
# this is; "update-check" compares it with the newest one.
fetch_app() { # <image|build> <git url or empty>
  rm -f "$DIR/version.new"
  if [ "$1" = build ]; then
    [ -z "$2" ] || clone "$2" src
    [ -f "$DIR/src/Dockerfile" ] && [ ! -L "$DIR/src/Dockerfile" ] || exit 20
    build_image
  else
    shown compose pull --quiet web || exit 24
    image=$(compose config --images web)
    docker image inspect -f '{{range .RepoDigests}}{{println .}}{{end}}' "$image" | sed -n 's/.*@//p' >"$DIR/version.new"
  fi
}

# The fetched version is now the one that runs.
keep_version() {
  if [ -f "$DIR/version.new" ]; then mv "$DIR/version.new" "$DIR/version"; else rm -f "$DIR/version"; fi
}

prune_images() { docker image prune -f --filter "label=hc-site=$ID" >/dev/null 2>&1 || true; }

web_containers() { docker ps -aq --no-trunc --filter "label=com.docker.compose.project=hc-site-$ID" --filter "label=com.docker.compose.service=web"; }

# Prints the status code that a container answers a visitor with, or nothing.
# nc and not wget, because a redirect could lead to another client's site. The
# sleep keeps the connection open, as some servers give up when it half closes.
http_status() { # <address> <port> <host>
  { printf 'GET / HTTP/1.1\r\nHost: %s\r\nX-Forwarded-Proto: https\r\nUser-Agent: HeyCloud-Check\r\nConnection: close\r\n\r\n' "$3"; sleep 5; } |
    docker exec -i "$CADDY" nc -w 10 "$1" "$2" 2>/dev/null | head -n 1 | tr -d '\r' | sed -n 's|^HTTP/[0-9.]* \([0-9][0-9][0-9]\).*|\1|p'
}

# Undoes an update that did not make it. The old version never stopped.
drop_next() {
  docker rm -f "hc-site-$ID-next" >/dev/null 2>&1 || true
  # Otherwise the name of the image would belong to a version that never ran.
  if [ "$1" = build ] && [ -n "$old_image" ]; then docker tag "$old_image" "hc-app-$ID" || true; fi
  rm -f "$DIR/compose.new.yml" "$DIR/compose.next.yml" "$DIR/version.new" "$CONF.new" "$CONF.final"
  rm -rf "$DIR/src" "$DIR/build.env"
  prune_images
}

wait_ready() { # <port> [container]
  web=${2:-hc-site-$ID}
  n=0
  until docker exec "$CADDY" nc -z -w 2 "$web" "$1" >/dev/null 2>&1; do
    n=$((n + 1))
    if [ "$n" -ge 90 ]; then
      echo "the container did not open port $1 in time"
      shown docker logs --tail 50 "$web" || true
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

installed() { command -v "$1" >/dev/null 2>&1; }

docker_ready() { $SUDO docker info >/dev/null 2>&1 && $SUDO docker compose version >/dev/null 2>&1 && $SUDO docker buildx version >/dev/null 2>&1; }

# Shows the output of a command only when it fails.
quiet() {
  out=$(mktemp)
  "$@" >"$out" 2>&1 || {
    s=$?
    tail -n 40 "$out"
    rm -f "$out"
    return "$s"
  }
  rm -f "$out"
}

# Docker's own package repository, as its documentation describes.
install_docker() {
  . /etc/os-release
  if installed apt-get; then
    case $ID in
      ubuntu | debian) distro=$ID codename=${VERSION_CODENAME:-} ;;
      *)
        case " ${ID_LIKE:-} " in
          *" ubuntu "*) distro=ubuntu codename=${UBUNTU_CODENAME:-} ;;
          *" debian "*) distro=debian codename=${DEBIAN_CODENAME:-${VERSION_CODENAME:-}} ;;
          *) exit 31 ;;
        esac
        ;;
    esac
    [ -n "$codename" ] || exit 31
    # A new server often still runs its first automatic updates, so wait.
    apt="$SUDO env DEBIAN_FRONTEND=noninteractive NEEDRESTART_MODE=a apt-get -q -o DPkg::Lock::Timeout=600 -o Dpkg::Options::=--force-confold"
    quiet $apt update
    quiet $apt install -y ca-certificates curl util-linux
    $SUDO install -m 0755 -d /etc/apt/keyrings
    $SUDO curl -fsSL "https://download.docker.com/linux/$distro/gpg" -o /etc/apt/keyrings/docker.asc
    $SUDO chmod a+r /etc/apt/keyrings/docker.asc
    echo "deb [arch=$(dpkg --print-architecture) signed-by=/etc/apt/keyrings/docker.asc] https://download.docker.com/linux/$distro $codename stable" |
      $SUDO tee /etc/apt/sources.list.d/docker.list >/dev/null
    quiet $apt update
    quiet $apt install -y docker-ce docker-ce-cli containerd.io docker-buildx-plugin docker-compose-plugin
  elif installed dnf; then
    case $ID in
      fedora | rhel) distro=$ID ;;
      *) distro=centos ;; # AlmaLinux and Rocky Linux use the CentOS packages.
    esac
    quiet $SUDO dnf -y install curl util-linux
    $SUDO curl -fsSL "https://download.docker.com/linux/$distro/docker-ce.repo" -o /etc/yum.repos.d/docker-ce.repo
    quiet $SUDO dnf -y install docker-ce docker-ce-cli containerd.io docker-buildx-plugin docker-compose-plugin
  else
    exit 31
  fi
}

start_docker() {
  if installed systemctl && [ -d /run/systemd/system ]; then
    $SUDO systemctl enable --now docker
  else
    $SUDO service docker start
  fi
  n=0
  until docker_ready; do
    n=$((n + 1))
    [ "$n" -lt 30 ] || return 1
    sleep 1
  done
}

# Another web server would keep Caddy from starting.
check_ports() {
  if $SUDO docker inspect "$CADDY" >/dev/null 2>&1 || ! installed ss; then return 0; fi
  used=$($SUDO ss -Hltnp '( sport = :80 or sport = :443 )')
  if [ -n "$used" ]; then
    echo "$used"
    exit 32
  fi
}

# Client containers can reach Caddy, so its metrics need a password.
caddy_metrics() {
  mkdir -p "$ROOT/monitoring" "$ROOT/caddy/metrics"
  [ -s "$ROOT/monitoring/caddy-token" ] || od -An -N24 -tx1 /dev/urandom | tr -d ' \n' >"$ROOT/monitoring/caddy-token"
  # Prometheus runs as another user.
  chmod 644 "$ROOT/monitoring/caddy-token"
  cat >"$ROOT/caddy/metrics/metrics.caddy" <<CADDYFILE
http://:9180 {
	@prometheus header Authorization "Bearer $(cat "$ROOT/monitoring/caddy-token")"
	handle @prometheus {
		metrics
	}
	handle {
		respond 404
	}
}
CADDYFILE
}

# Ports of a container cannot change, so a Caddy without the metrics port is
# replaced. Certificates are in a volume; sites are away for a few seconds.
replace_old_caddy() {
  lock
  if docker inspect "$CADDY" >/dev/null 2>&1 && [ -z "$(docker port "$CADDY" 9180/tcp 2>/dev/null)" ]; then
    echo "replacing Caddy to open its metrics port"
    networks=$(docker inspect -f '{{range $name, $_ := .NetworkSettings.Networks}}{{$name}} {{end}}' "$CADDY")
    docker pull -q caddy:2-alpine
    docker rm -f "$CADDY" >/dev/null
    run_caddy
    for network in $networks; do
      [ "$network" = bridge ] || docker network connect "$network" "$CADDY"
    done
  fi
  unlock
}

start_monitoring() {
  # cAdvisor needs containerd, which Docker may run by itself.
  containerd=/run/containerd/containerd.sock
  [ -S "$containerd" ] || containerd=/run/docker/containerd/containerd.sock
  echo "CONTAINERD_SOCKET=$containerd" >"$ROOT/monitoring/.env"
  mon="docker compose --ansi never --progress plain -f $ROOT/monitoring/compose.yml"
  $mon pull --quiet
  $mon up -d --remove-orphans 2>&1
  # Prometheus only reads its configuration at the start.
  $mon restart prometheus 2>&1
  n=0
  until docker exec heycloud-prometheus wget -q -O /dev/null http://127.0.0.1:19090/-/ready 2>/dev/null; do
    n=$((n + 1))
    if [ "$n" -ge 60 ]; then
      docker logs --tail 20 heycloud-prometheus 2>&1
      exit 33
    fi
    sleep 1
  done
}

case $CMD in
  prepare)
    # The script itself is on stdin, so nothing here may read it.
    SUDO=
    if [ "$(id -u)" != 0 ]; then
      SUDO="sudo -n"
      $SUDO true </dev/null || exit 30
    fi
    check_ports </dev/null
    if docker_ready </dev/null; then
      echo "Docker is already installed"
    else
      installed dockerd || (install_docker) </dev/null
      # Older servers may have Docker without its plugins.
      start_docker </dev/null || { (install_docker) </dev/null && start_docker </dev/null; }
    fi
    $SUDO mkdir -p "$ROOT"
    if [ -n "$SUDO" ]; then
      $SUDO chown "$(id -u):$(id -g)" "$ROOT"
      # Counts from the next login.
      $SUDO usermod -aG docker "$(id -un)" </dev/null
    fi
    echo "Docker $($SUDO docker version --format '{{.Server.Version}}' </dev/null)"
    ;;
  caddy)
    caddy_metrics
    replace_old_caddy </dev/null
    ensure_caddy </dev/null
    reload_caddy </dev/null
    ;;
  monitoring) start_monitoring </dev/null ;;
  probe)
    echo "cpu=$(nproc)"
    awk '/^MemTotal/{t=$2} /^MemAvailable/{a=$2} END{printf "ram_total=%d\nram_used=%d\n", t/1024, (t-a)/1024}' /proc/meminfo
    df -Pk / | awk 'NR==2{printf "disk_total=%d\ndisk_used=%d\n", $2/1048576, $3/1048576}'
    if docker compose version >/dev/null 2>&1; then
      echo "docker=$(docker version --format '{{.Server.Version}}' 2>/dev/null || true)"
    fi
    if [ "$(docker inspect -f '{{.State.Running}}' "$CADDY" 2>/dev/null)" = true ]; then echo "caddy=1"; fi
    ;;
  unpack) # <id>, reads the project as a .tar.gz from stdin
    rm -rf "$DIR/src"
    mkdir -p "$DIR/src"
    tar -xzf - -C "$DIR/src" --no-same-owner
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
      # The running version stays up until the new image is ready.
      *) fetch_app "$5" "$6" ;;
    esac
    if has_db; then start_db; fi
    compose up -d --no-deps --force-recreate --remove-orphans web
    wait_ready "$4"
    activate_config
    keep_version
    if [ "$5" = build ]; then prune_images; fi
    ;;
  update) # <id> <port> <image|build> <git url or empty> <host>, reads compose.new.yml
    # Runs the new version next to the old one, and only switches once it works.
    # A run whose connection broke may still be busy.
    exec 8>"$DIR/.update.lock"
    flock 8
    site=hc-site-$ID
    # A run that stopped halfway through the switch had already removed the old one.
    if ! docker inspect "$site" >/dev/null 2>&1; then docker rename "$site-next" "$site" 2>/dev/null || true; fi
    old=$(docker inspect -f '{{.Id}}' "$site" 2>/dev/null || true)
    old_image=$(docker inspect -f '{{.Image}}' "$site" 2>/dev/null || true)
    for c in $(web_containers); do [ "$c" = "$old" ] || docker rm -f "$c" >/dev/null; done

    trap 'drop_next "$4"' EXIT
    # A subshell, because build_image has an EXIT trap of its own.
    FILE=$DIR/compose.new.yml
    (fetch_app "$4" "$5")
    # Two containers of one service cannot share a fixed name. Compose makes the
    # second one, so that it also treats it as its own later.
    (umask 077 && sed "/container_name: $site\$/d" "$DIR/compose.new.yml" >"$DIR/compose.next.yml")
    count=1
    [ -z "$old" ] || count=2
    FILE=$DIR/compose.next.yml
    compose up -d --no-deps --no-recreate --scale "web=$count" web
    new=
    for c in $(web_containers); do [ "$c" = "$old" ] || new=$c; done
    docker rename "$new" "$site-next"
    echo "@step check"
    wait_ready "$3" "$site-next"
    status=$(http_status "$site-next" "$3" "$6")
    case $status in
      '' | 5*)
        # Fine only if the old version is no better.
        before=$(http_status "$site" "$3" "$6")
        case $before in
          '' | 5*) ;;
          *)
            echo "the new version answers \"$status\", the old one $before"
            shown docker logs --tail 50 "$new" || true
            exit 26
            ;;
        esac
        ;;
    esac
    # http_status took five seconds, enough for a crash right after the start.
    if [ "$(docker inspect -f '{{.State.Running}} {{.RestartCount}}' "$new")" != "true 0" ]; then
      shown docker logs --tail 50 "$new" || true
      exit 27
    fi

    echo "@step switch"
    # By address, because the name changes in a moment.
    ip=$(docker inspect -f "{{(index .NetworkSettings.Networks \"hc-net-$ID\").IPAddress}}" "$new")
    cp "$CONF.new" "$CONF.final"
    sed "s/reverse_proxy $site:/reverse_proxy $ip:/" "$CONF.final" >"$CONF.new"
    activate_config
    # From here on visitors use the new version, so nothing is undone any more.
    trap - EXIT
    FILE=$DIR/compose.yml
    mv "$DIR/compose.new.yml" "$FILE"
    rm -f "$DIR/compose.next.yml"
    keep_version
    if [ -n "$old" ]; then
      # Requests that the old version is still answering get time to finish.
      sleep 5
      docker stop -t 30 "$old" >/dev/null
      docker rm -f "$old" >/dev/null
    fi
    docker rename "$new" "$site"
    mv "$CONF.final" "$CONF.new"
    activate_config
    if [ "$4" = build ]; then prune_images; fi
    ;;
  update-check) # <id> <image|build> <image or git url>
    if [ "$3" = build ]; then
      latest=$(docker run --rm -e GIT_TERMINAL_PROMPT=0 alpine/git ls-remote -- "$4" HEAD | cut -f 1) || exit 21
      [ -n "$latest" ] || exit 21
    else
      latest=$(docker buildx imagetools inspect --format '{{.Manifest.Digest}}' "$4") || exit 24
    fi
    current=$(head -n 1 "$DIR/version" 2>/dev/null || true)
    # An image can be known under several digests.
    if grep -qxF "$latest" "$DIR/version" 2>/dev/null; then current=$latest; fi
    echo "current=$current"
    echo "latest=$latest"
    ;;
  restart) # <id> <port>
    if has_db; then
      compose restart db
      start_db
    fi
    compose restart --no-deps web
    wait_ready "$3"
    ;;
  configure) activate_config ;; # <id>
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
    db_dump
    ;;
  db-import) # <id>, reads the dump from stdin
    compose stop web </dev/null >&2 || true
    db_load
    ;;
  db-backup) # <id>, writes a gzipped dump to stdout while the site keeps running
    db_dump
    ;;
  db-restore) # <id>, reads a gzipped dump from stdin
    # A backend that was never installed here has no container to stop.
    compose stop web </dev/null >&2 || true
    db_load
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
