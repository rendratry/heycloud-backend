# Runs on a VPS node through "sh -s". Usage: node.sh <command> <id> [args]
# "prepare" turns a fresh server into a node. Everything else needs Docker with
# the compose plugin, and write access to /opt/heycloud.
#
# Exit codes 20 to 29 are problems the client can solve, and 30 to 34 problems
# the superadmin can solve. ssh.go and setup.go explain them.
set -eu

ROOT=/opt/heycloud
CADDY=heycloud-caddy
CMD=$1
ID=${2:-0}
DIR=$ROOT/sites/$ID
CONF=$ROOT/caddy/sites/$ID.caddy
# The file system tools are not in the path of every SSH user.
PATH=$PATH:/usr/sbin:/sbin

# "update" sets FILE while the new version is not the current one yet.
FILE=$DIR/compose.yml
# files.yml adds the kept folders. See keep_files.
compose() {
  kept=
  if [ -f "$DIR/files.yml" ]; then kept="-f $DIR/files.yml"; fi
  docker compose --ansi never --progress plain -f "$FILE" $kept "$@" 2>&1
}

as_root() { if [ "$(id -u)" = 0 ]; then "$@"; else sudo -n "$@"; fi; }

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
  has_web || return 0
  # Fails when already connected, which is fine; wait_ready catches real problems.
  docker network connect "hc-net-$ID" "$CADDY" 2>/dev/null || true
}

has_db() { grep -q "container_name: hc-db-$ID\$" "$DIR/compose.yml"; }

has_web() { grep -q "container_name: hc-site-$ID\$" "$DIR/compose.yml"; }

# The service that uses the database: the client's application, or the gate that
# lets in connections from the internet.
front() { if has_web; then echo web; else echo gate; fi; }

# A stopped gate reads the list when it starts.
gate_reload() {
  [ "$(docker inspect -f '{{.State.Running}}' "hc-gate-$ID" 2>/dev/null)" = true ] || return 0
  docker exec "hc-gate-$ID" nginx -c /gate/nginx.conf -s reload 2>&1
}

wait_gate() {
  n=0
  until docker exec "hc-gate-$ID" nc -z -w 2 127.0.0.1 7000 >/dev/null 2>&1; do
    n=$((n + 1))
    if [ "$n" -ge 20 ]; then
      echo "the gate of the database did not start; last output:"
      docker logs --tail 20 "hc-gate-$ID" 2>&1 || true
      return 1
    fi
    sleep 1
  done
}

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
    mariadb) docker exec "hc-db-$1" sh -c 'MYSQL_PWD=$MYSQL_PASSWORD exec mariadb-admin ping --skip-ssl-verify-server-cert -h127.0.0.1 -u"$MYSQL_USER" --silent' ;;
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

# Files of an application live in a file system of its own, inside one file on
# the server: files/<id>.img, mounted at files/<id>. So a full one can harm
# nobody else, and the application can still delete to make room. Each kept
# folder is one entry at the top, named after its path with "%" for "/". The
# container sees only what is inside those entries and can never replace one
# with a link to somewhere else on the server.

mount_files() ( # <id>
  image=$ROOT/files/$1.img
  [ -f "$image" ] || exit 0
  exec 8>"$ROOT/files/.lock"
  flock 8
  mountpoint -q "$ROOT/files/$1" || as_root mount -t ext4 -o loop,noatime,nosuid,nodev,discard "$image" "$ROOT/files/$1"
)

# Mounts everything before Docker starts the containers after a reboot.
install_mount_unit() {
  unit=/etc/systemd/system/heycloud-files.service
  if [ ! -d /run/systemd/system ] || [ -f "$unit" ]; then return 0; fi
  as_root tee "$unit" >/dev/null <<UNIT
[Unit]
Description=Hey Cloud application files
Before=docker.service
RequiresMountsFor=$ROOT

[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=/bin/sh -c 'for i in $ROOT/files/*.img; do d=\$\${i%%.img}; [ ! -f "\$\$i" ] || mountpoint -q "\$\$d" || mount -t ext4 -o loop,noatime,nosuid,nodev,discard "\$\$i" "\$\$d" || true; done'

[Install]
WantedBy=multi-user.target
UNIT
  as_root systemctl daemon-reload
  quiet as_root systemctl enable heycloud-files.service
}

# Creates the file system, or gives it another limit while the application runs.
# It gets larger, but never smaller: what is above the limit is taken by a file
# of root instead. "+" is never part of a kept folder's name. The image only
# takes the space that is used.
ensure_files() { # <mb>
  mkdir -p "$ROOT/files/$ID"
  # A little more, because the file system needs some for itself.
  size=$(($1 + $1 / 16 + 32))
  image=$ROOT/files/$ID.img
  if [ ! -f "$image" ]; then
    rm -f "$image.new"
    truncate -s "${size}M" "$image.new"
    quiet mkfs.ext4 -q -F -m 0 -b 4096 "$image.new"
    mv "$image.new" "$image"
    install_mount_unit
  elif [ "$(stat -c %s "$image")" -lt $((size * 1048576)) ]; then
    truncate -s "${size}M" "$image"
  fi
  mount_files "$ID"
  # Does nothing when the size is right, and repeats an interrupted change.
  device=$(findmnt -no SOURCE "$ROOT/files/$ID")
  as_root losetup -c "$device"
  quiet as_root resize2fs "$device"
  reserved=$ROOT/files/$ID/hc+reserved
  as_root rm -f "$reserved"
  extra=$(($(stat -c %s "$image") / 1048576 - size))
  # Files above the limit stay, so only what is free can be taken.
  free=$(df -Pm "$ROOT/files/$ID" | awk 'NR == 2 {print $4}')
  if [ "$extra" -gt "$free" ]; then extra=$free; fi
  if [ "$extra" -gt 0 ]; then quiet as_root fallocate -l "${extra}M" "$reserved" || true; fi
}

# Runs a script in a throwaway container that sees only these files, at /to:
# root on the server must not follow links that the application made.
in_files() { docker run --rm -i --network none -v "$ROOT/files/$ID:/to" caddy:2-alpine sh -euc "$@"; }

# Decides which folders outlive a deployment, and writes them to files.yml.
# "+<folder>" is always kept, "?<folder>" when the image or an earlier version
# has it. Relative ones are in the working folder of the image. Folders that the
# image declares as VOLUME are kept too.
keep_files() { # <mb> <folder>...
  ensure_files "$1"
  shift
  image=$(sed -n 's/^    image: "\(.*\)"$/\1/p' "$FILE")
  workdir=$(docker image inspect -f '{{.Config.WorkingDir}}' "$image")
  workdir=/$(echo "$workdir" | sed 's|^/*||; s|/*$||')
  # Never started, only read from.
  docker rm -fv "hc-look-$ID" >/dev/null 2>&1 || true
  docker create --name "hc-look-$ID" --network none "$image" x >/dev/null
  {
    printf '%s\n' "$@"
    docker image inspect -f '{{range $path, $_ := .Config.Volumes}}!{{$path}}{{"\n"}}{{end}}' "$image" | head -n 10
  } >"$DIR/folders"
  printf 'services:\n  web:\n    volumes:\n' >"$DIR/files.new"
  failed=0
  while read -r spec; do
    [ -n "$spec" ] || continue
    path=${spec#?}
    keep_folder "${spec%"$path"}" "$path" </dev/null || { failed=$? && break; }
  done <"$DIR/folders"
  docker rm -fv "hc-look-$ID" >/dev/null 2>&1 || true
  rm -f "$DIR/folders"
  [ "$failed" = 0 ] || exit "$failed"
  if grep -q source: "$DIR/files.new"; then mv "$DIR/files.new" "$DIR/files.yml"; else rm -f "$DIR/files.new" "$DIR/files.yml"; fi
}

keep_folder() { # <+|?|!> <folder>
  path=$2
  case $path in
    /*) ;;
    *)
      # Nobody chose the root folder as the place for a project.
      if [ "$workdir" = / ] && [ "$1" = '?' ]; then return 0; fi
      path=${workdir%/}/$path
      ;;
  esac
  path=${path%/}
  case $path/ in
    *[!A-Za-z0-9._/-]* | *//* | */../* | */./* | / | /bin/* | /dev/* | /etc/* | /lib/* | /lib64/* | /proc/* | /run/* | /sbin/* | /sys/* | /tmp/* | /var/run/*) return 0 ;;
  esac
  # A new version would never arrive in a kept folder that holds the code.
  if [ "$1" = + ]; then
    case $workdir/ in "$path"/*)
      echo "@client Folder $path berisi kode aplikasi, jadi tidak bisa disimpan. Pilih folder di dalamnya."
      return 28 ;;
    esac
  fi
  if grep -qxF "        target: \"$path\"" "$DIR/files.new"; then return 0; fi
  name=$(echo "${path#/}" | sed 's|/|%|g')
  if [ "$1" = '?' ] && [ ! -d "$ROOT/files/$ID/$name" ] && ! docker cp "hc-look-$ID:$path" - >/dev/null 2>&1; then return 0; fi
  # What the image has is added, but what is there already always wins.
  { docker cp "hc-look-$ID:$path" - 2>/dev/null || true; } | in_files '
    merge() {
      local f t
      for f in "$1"/* "$1"/.[!.]* "$1"/..?*; do
        t=$2/${f##*/}
        if [ ! -e "$f" ] && [ ! -L "$f" ]; then continue; fi
        if [ ! -e "$t" ] && [ ! -L "$t" ]; then mv "$f" "$t"
        elif [ -d "$f" ] && [ ! -L "$f" ] && [ -d "$t" ] && [ ! -L "$t" ]; then merge "$f" "$t"; fi
      done
    }
    rm -rf /to/.new; mkdir /to/.new
    trap "rm -rf /to/.new" EXIT
    cat >/to/.new/tar || exit 26
    if [ -s /to/.new/tar ]; then
      mkdir /to/.new/x; tar -xpf /to/.new/tar -C /to/.new/x || exit 26
      rm /to/.new/tar
    fi
    from=/to/.new/x/${1##*%}
    if [ -L "$from" ] || [ -e "$from" ] && [ ! -d "$from" ]; then exit 27; fi
    if [ -d "/to/$1" ]; then
      [ ! -d "$from" ] || merge "$from" "/to/$1"
    elif [ -d "$from" ]; then
      mv "$from" "/to/$1"
      # STORAGE_DIR is promised to be writable, whoever owns it in the image.
      [ "$1" != data ] || chmod 777 /to/data
    else mkdir -m 777 "/to/$1"; fi
  ' sh "$name" >"$DIR/keep.log" 2>&1 || {
    s=$?
    case $1$s in
      +27)
        echo "@client $path adalah berkas, bukan folder. Tulis folder tempat berkas itu berada."
        s=28 ;;
      ?27) s=0 ;;
      *) cat "$DIR/keep.log" ;;
    esac
    rm -f "$DIR/keep.log"
    return "$s"
  }
  rm -f "$DIR/keep.log"
  cat >>"$DIR/files.new" <<YAML
      - type: bind
        source: "$ROOT/files/$ID/$name"
        target: "$path"
        bind:
          create_host_path: false
YAML
}

# Prints the use in MB and the kept folders. A container that started without
# its files, because the server was still starting, is started again.
files_check() { # <id>
  [ -f "$ROOT/files/$1.img" ] || return 1
  if ! mountpoint -q "$ROOT/files/$1"; then
    mount_files "$1" || return 1
    docker start "hc-site-$1" >/dev/null 2>&1 || true
  fi
  used=$(df -Pm "$ROOT/files/$1" | awk 'NR == 2 {print $3}')
  case $used in '' | *[!0-9]*) return 1 ;; esac
  used=$((used - $(stat -c %b "$ROOT/files/$1/hc+reserved" 2>/dev/null || echo 0) / 2048))
  echo "files $1 $used $(sed -n 's/^        target: "\(.*\)"$/\1/p' "$ROOT/sites/$1/files.yml" 2>/dev/null | tr '\n' ' ')"
}

# A gzipped tar on stdout. Exit code 1 means that files changed meanwhile, which
# is normal while the application runs.
files_dump() {
  mount_files "$ID" >&2
  as_root tar -C "$ROOT/files/$ID" --format=gnu --numeric-owner --exclude=./lost+found --exclude=./hc+reserved --exclude=./.new -I 'gzip -1' -cf - . || [ $? = 1 ]
}

files_load() { # <mb>
  ensure_files "$1" </dev/null >&2
  in_files 'find /to -mindepth 1 -maxdepth 1 ! -name lost+found ! -name hc+reserved -exec rm -rf {} +; tar -xpzf - -C /to' >&2
}

# Clients choose the repository, so everything that reads one has limits.
GIT_LIMITS="--memory 1g --memory-swap 1g --cpus 1 --pids-limit 256 --security-opt no-new-privileges"
MAX_REPO_MB=1024

folder_mb() { du -sm "$1" 2>/dev/null | cut -f 1; }

# Stops a container as soon as the folder it fills is too large.
stop_when_large() { # <container> <folder>
  # Ends by itself, in case nobody is left to stop it.
  for _ in $(seq 700); do
    sleep 1
    size=$(folder_mb "$2")
    if [ "${size:-0}" -gt "$MAX_REPO_MB" ]; then docker rm -f "$1" >/dev/null 2>&1 || true; fi
  done
}

# git.env holds the token for a private repository, see gitEnv in render.go. It
# is gone after the clone, also when the connection to the API breaks. A subshell
# keeps the traps of the caller.
clone() ( # <git url, with #branch or without> <target folder in $DIR>
  trap 'rm -f "$DIR/git.env"' EXIT
  trap 'exit 21' HUP INT TERM
  rm -rf "$DIR/$2"
  url=${1%%#*}
  branch=${1#"$url"}
  login=
  if [ -f "$DIR/git.env" ]; then login="--env-file=$DIR/git.env"; fi
  docker rm -f "hc-clone-$ID" >/dev/null 2>&1 || true
  stop_when_large "hc-clone-$ID" "$DIR/$2" </dev/null >/dev/null 2>&1 &
  watcher=$!
  s=0
  shown timeout -k 10 600 docker run --rm --name "hc-clone-$ID" $GIT_LIMITS --ulimit "fsize=$((MAX_REPO_MB * 1048576))" \
    --user "$(id -u):$(id -g)" ${login:+"$login"} -e HOME=/tmp -e GIT_TERMINAL_PROMPT=0 -v "$DIR:/out" \
    alpine/git clone --quiet --depth 1 ${branch:+"--branch=${branch#?}"} -- "$url" "/out/$2" || s=$?
  rm -f "$DIR/git.env"
  kill "$watcher" 2>/dev/null || true
  docker rm -f "hc-clone-$ID" >/dev/null 2>&1 || true
  size=$(folder_mb "$DIR/$2")
  if [ "$s" = 124 ] || [ "${size:-0}" -gt "$MAX_REPO_MB" ]; then
    echo "@client Dihentikan: repositori lebih dari 1 GB, atau pengunduhannya melebihi 10 menit."
    s=1
  fi
  if [ "$s" != 0 ]; then
    rm -rf "$DIR/$2"
    exit 21
  fi
  docker run --rm --network none --user "$(id -u):$(id -g)" -v "$DIR:/out" alpine/git -C "/out/$2" rev-parse HEAD >"$DIR/version.new"
  rm -rf "$DIR/$2/.git"
  # The same words that refuse a ZIP. guard.sh finds what this cannot see.
  if grep -rIlqiE 'stratum\+(tcp|ssl)://|xmrig|coinhive' "$DIR/$2"; then
    rm -rf "$DIR/$2"
    exit 25
  fi
)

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
# repository, or from the project that "unpack" or "fetch" left. Also notes which version
# this is; "update-check" compares it with the newest one.
fetch_app() { # <image|build> <git url or empty>
  if [ "$1" = build ]; then
    if [ -n "$2" ]; then
      rm -f "$DIR/version.new"
      clone "$2" src
    fi
    [ -f "$DIR/src/Dockerfile" ] && [ ! -L "$DIR/src/Dockerfile" ] || exit 20
    build_image
  else
    rm -f "$DIR/version.new"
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
http_status() { # <address> <port> <host> [<seconds>]
  { printf 'GET / HTTP/1.1\r\nHost: %s\r\nX-Forwarded-Proto: https\r\nUser-Agent: HeyCloud-Check\r\nConnection: close\r\n\r\n' "$3"; sleep "${4:-5}"; } |
    docker exec -i "$CADDY" nc -w 10 "$1" "$2" 2>/dev/null | head -n 1 | tr -d '\r' | sed -n 's|^HTTP/[0-9.]* \([0-9][0-9][0-9]\).*|\1|p'
}

# Undoes an update that did not make it. The old version never stopped.
drop_next() {
  docker rm -f "hc-site-$ID-next" >/dev/null 2>&1 || true
  # Otherwise the name of the image would belong to a version that never ran.
  if [ "$1" = build ] && [ -n "$old_image" ]; then docker tag "$old_image" "hc-app-$ID" || true; fi
  rm -f "$DIR/compose.new.yml" "$DIR/compose.next.yml" "$DIR/version.new" "$CONF.new" "$CONF.final"
  rm -rf "$DIR/src" "$DIR/build.env"
  if [ -f "$DIR/files.old" ]; then mv "$DIR/files.old" "$DIR/files.yml"; fi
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

# A move to another server, see internal/orchestrator/move.go. "move-..." commands
# are for one of the two servers; the API carries the data between them.

# Lists the kept files with "find" in the given format, one per NUL.
files_list() { # <printf format>
  mount_files "$ID" >&2
  as_root find "$ROOT/files/$ID" -mindepth 1 \( -path "$ROOT/files/$ID/lost+found" -o -path "$ROOT/files/$ID/hc+reserved" -o -path "$ROOT/files/$ID/.new" \) -prune \
    -o ! -type s -printf "$1" | LC_ALL=C sort -z
}

# With the time of the last change to anything about it, which nobody can fake.
files_snapshot() { files_list '%y %s %T@ %C@ %U %G %m %P\0'; }

# One line that is the same on both servers when the files are. The times of
# folders and links do not survive every tar.
files_sum() {
  mount_files "$ID" >&2
  as_root find "$ROOT/files/$ID" -mindepth 1 \( -path "$ROOT/files/$ID/lost+found" -o -path "$ROOT/files/$ID/hc+reserved" -o -path "$ROOT/files/$ID/.new" \) -prune \
    -o -type f -printf 'f %s %Ts %U %G %m %P\0' -o -type d -printf 'd %U %G %m %P\0' -o ! -type s -printf '%y %l %P\0' | LC_ALL=C sort -z | sha256sum
}

# The number of rows in every table, and of everything else with a name.
db_sum() {
  case $(db_engine "$ID") in
    postgresql)
      db_sql "$ID" <<'SQL'
SELECT format('SELECT %L, count(*) FROM ONLY %I.%I', n.nspname || '.' || c.relname, n.nspname, c.relname)
  FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
  WHERE c.relkind = 'r' AND c.relpersistence <> 't' AND n.nspname !~ '^pg_' AND n.nspname <> 'information_schema' ORDER BY n.nspname, c.relname \gexec
SELECT c.relkind, count(*) FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
  WHERE n.nspname !~ '^pg_' AND n.nspname <> 'information_schema' AND c.relpersistence <> 't' GROUP BY 1 ORDER BY 1;
SELECT schemaname, sequencename, last_value FROM pg_sequences ORDER BY 1, 2;
SQL
      ;;
    # Keys that expire may do so at any moment.
    valkey) docker exec "hc-db-$ID" sh -c 'REDISCLI_AUTH=$ROOT_PASSWORD valkey-cli --user root info keyspace' | tr -d '\r' |
      sed -n 's/^\(db[0-9]*\):keys=\([0-9]*\),expires=\([0-9]*\).*/\1 \2 \3/p' | awk '$2 > $3 {print $1, $2 - $3}' ;;
    *)
      counts=$(echo "SELECT CONCAT('SELECT ', QUOTE(table_name), ', COUNT(*) FROM app.\`', REPLACE(table_name, '\`', '\`\`'), '\`;') FROM information_schema.tables
        WHERE table_schema = 'app' AND table_type = 'BASE TABLE' ORDER BY table_name;" | db_sql "$ID") || return 1
      echo "$counts
        SELECT 'views', COUNT(*) FROM information_schema.views WHERE table_schema = 'app';
        SELECT 'routines', COUNT(*) FROM information_schema.routines WHERE routine_schema = 'app';
        SELECT 'triggers', COUNT(*) FROM information_schema.triggers WHERE trigger_schema = 'app';
        SELECT 'events', COUNT(*) FROM information_schema.events WHERE event_schema = 'app';" | db_sql "$ID"
      ;;
  esac
}

# The port of the running version. Empty for a suspended site, or one that moved.
conf_port() { sed -n "s/.*reverse_proxy hc-site-$ID:\([0-9]*\).*/\1/p" "$CONF" 2>/dev/null | head -n 1; }

free_mb() { df -Pm "$1" | awk 'NR == 2 {print $4}'; }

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
    quiet $apt install -y ca-certificates curl util-linux e2fsprogs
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
    quiet $SUDO dnf -y install curl util-linux e2fsprogs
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
  mkdir -p "$ROOT/monitoring" "$ROOT/caddy/metrics" "$ROOT/caddy/visits"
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
  # These only read their configuration at the start.
  $mon restart prometheus visits 2>&1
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
    # For the files of applications, see mount_files.
    [ -e /dev/loop-control ] || $SUDO modprobe loop </dev/null || exit 34
    installed mkfs.ext4 || exit 34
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
  visits) docker exec heycloud-visits cat /state/report.json </dev/null ;;
  probe)
    echo "cpu=$(nproc)"
    awk '/^MemTotal/{t=$2} /^MemAvailable/{a=$2} END{printf "ram_total=%d\nram_used=%d\n", t/1024, (t-a)/1024}' /proc/meminfo
    df -Pk / | awk 'NR==2{printf "disk_total=%d\ndisk_used=%d\n", $2/1048576, $3/1048576}'
    if docker compose version >/dev/null 2>&1; then
      echo "docker=$(docker version --format '{{.Server.Version}}' 2>/dev/null || true)"
    fi
    if [ "$(docker inspect -f '{{.State.Running}}' "$CADDY" 2>/dev/null)" = true ]; then echo "caddy=1"; fi
    ;;
  guard) # looks for miners and blocks mining pools, see guard.sh
    (
      PATH=$PATH:/usr/sbin:/sbin
      SUDO=
      [ "$(id -u)" = 0 ] || SUDO="sudo -n"
      cd "$ROOT/guard"
      exec 9>.lock
      flock -w 60 9
      if ! installed nft; then
        if installed apt-get; then
          apt="$SUDO env DEBIAN_FRONTEND=noninteractive NEEDRESTART_MODE=a apt-get -q -o DPkg::Lock::Timeout=60"
          { quiet $apt update && quiet $apt install -y nftables; } || true
        else
          quiet $SUDO dnf -y install nftables || true
        fi
      fi
      docker ps --no-trunc --filter name=^hc-site- --format '{{.ID}} {{.Names}}' >containers
      $SUDO sh ./guard.sh
    ) </dev/null
    ;;
  unpack) # <id>, reads the project as a .tar.gz from stdin
    rm -rf "$DIR/src" "$DIR/version.new"
    mkdir -p "$DIR/src"
    tar -xzf - -C "$DIR/src" --no-same-owner
    ;;
  fetch) clone "$3" src ;; # <id> <git url>, leaves the project like "unpack" does
  main-files) # <id>, writes a .tar of the main folder of the project to stdout
    # All names, but only what detect.go reads of a frontend has its content.
    look=$(mktemp -d)
    trap 'rm -rf "$look"' EXIT
    cd "$DIR/src"
    find . -maxdepth 1 -type f -print0 | head -z -n 5000 | (cd "$look" && xargs -0 -r touch)
    for name in package.json .nvmrc .node-version Procfile next.config.js next.config.mjs next.config.cjs next.config.ts next.config.mts next.config.cts; do
      if [ -f "$name" ] && [ ! -L "$name" ]; then head -c 1048576 "$name" >"$look/$name"; fi
    done
    tar -C "$look" -cf - .
    ;;
  photos) # <id>, lists the photos of a page with their sizes
    [ ! -d "$DIR/public/photos" ] || find "$DIR/public/photos" -type f -printf '%f %s\n'
    ;;
  photos-add) # <id>, reads new ones as a .tar from stdin
    # A page from Git can have left a link here that leads out of the folder.
    if [ -L "$DIR/public/photos" ]; then rm -f "$DIR/public/photos"; fi
    (umask 022 && mkdir -p "$DIR/public/photos")
    tar -xf - -C "$DIR/public/photos" --no-same-owner
    ;;
  photos-drop) # <id> <name>...
    shift 2
    for name in "$@"; do rm -f "$DIR/public/photos/$name"; done
    ;;
  provision) # <id> <subnet> <port> <image|files|build> <git url or empty> [<mb for files> <folder>...]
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
    port=$4 source=$5
    shift 6
    if [ "$#" -gt 0 ]; then keep_files "$@" </dev/null; fi
    if has_db; then start_db; fi
    compose up -d --no-deps --force-recreate --remove-orphans web
    wait_ready "$port"
    activate_config
    keep_version
    if [ "$source" = build ]; then prune_images; fi
    ;;
  update) # <id> <port> <image|build> <git url or empty> <host> [<mb for files> <folder>...], reads compose.new.yml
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

    rm -f "$DIR/files.old"
    trap 'drop_next "$4"' EXIT
    # A subshell, because build_image has an EXIT trap of its own.
    FILE=$DIR/compose.new.yml
    (fetch_app "$4" "$5")
    # Both versions use the same folders for a moment. The new one may keep others.
    cp -p "$DIR/files.yml" "$DIR/files.old" 2>/dev/null || rm -f "$DIR/files.old"
    if [ "$#" -gt 6 ]; then (shift 6 && keep_files "$@") </dev/null; fi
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
            exit 29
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
    rm -f "$DIR/compose.next.yml" "$DIR/files.old"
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
      latest=$(timeout -k 5 60 docker run --rm $GIT_LIMITS -e GIT_TERMINAL_PROMPT=0 alpine/git ls-remote -- "$4" HEAD | cut -f 1) || exit 21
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
  db-provision) # <id> <subnet>, for a database without a backend
    ensure_network "$3"
    start_db
    compose pull --quiet gate || true
    compose up -d --no-deps gate
    wait_gate
    gate_reload
    ;;
  db-access) gate_reload ;; # <id>, after a new list of addresses was uploaded
  restart) # <id> <port>
    if has_db; then
      compose restart db
      start_db
    fi
    if ! has_web; then
      compose restart --no-deps gate
      wait_gate
      exit 0
    fi
    mount_files "$ID"
    compose restart --no-deps web
    wait_ready "$3"
    ;;
  configure) activate_config ;; # <id>
  suspend)
    if has_web; then activate_config; fi
    compose stop
    ;;
  unsuspend) # <id> <port>
    if has_db; then start_db; fi
    if ! has_web; then
      compose start gate
      wait_gate
      exit 0
    fi
    mount_files "$ID"
    compose start web
    wait_ready "$3"
    activate_config
    ;;
  teardown)
    rm -f "$CONF" "$CONF.new"
    reload_caddy || true
    docker rm -f "hc-return-$ID" >/dev/null 2>&1 || true
    [ -f "$DIR/compose.yml" ] && compose down --volumes
    if mountpoint -q "$ROOT/files/$ID"; then as_root umount "$ROOT/files/$ID"; fi
    rm -f "$ROOT/files/$ID.img" "$ROOT/files/$ID.img.new"
    # Only the empty folder it was mounted on.
    [ ! -d "$ROOT/files/$ID" ] || rmdir "$ROOT/files/$ID"
    docker network disconnect "hc-net-$ID" "$CADDY" 2>/dev/null || true
    docker network rm "hc-net-$ID" >/dev/null 2>&1 || true
    docker image rm -f "hc-app-$ID" >/dev/null 2>&1 || true
    rm -rf "$DIR"
    ;;
  db-start) # <id> <subnet>
    if has_web; then ensure_caddy; fi
    ensure_network "$3"
    start_db
    ;;
  db-export) # <id>, writes the dump to stdout
    start_db >&2
    # No writes may happen after the copy starts.
    compose stop "$(front)" >&2
    db_dump
    ;;
  db-import) # <id>, reads the dump from stdin
    compose stop "$(front)" </dev/null >&2 || true
    db_load
    ;;
  db-backup) # <id>, writes a gzipped dump to stdout while the site keeps running
    db_dump
    ;;
  db-restore) # <id>, reads a gzipped dump from stdin
    # A backend that was never installed here has no container to stop.
    compose stop "$(front)" </dev/null >&2 || true
    db_load
    ;;
  web-start) # <id>
    compose start "$(front)"
    ;;
  files-check) # <id>...
    shift
    for i in "$@"; do
      (files_check "$i") || echo "files of $i could not be measured"
    done
    ;;
  files-limit) ensure_files "$3" ;; # <id> <mb>
  files-state) # <id>, prints a value that changes with the files
    mount_files "$ID"
    as_root find "$ROOT/files/$ID" -mindepth 1 \( -path "$ROOT/files/$ID/lost+found" -o -path "$ROOT/files/$ID/hc+reserved" \) -prune -o -printf '%P\0%y %s %T@ %U %G %m %l\0' | sort -z | sha256sum
    ;;
  move-info) # <id> <host>, on the old server: what there is to move
    echo "arch=$(uname -m)"
    size() { if [ -n "$1" ]; then echo "$(($1))"; else echo 0; fi; }
    if has_web; then
      port=$(conf_port)
      echo "$port" >"$DIR/move.port"
      echo "port=$port"
      image=$(docker inspect -f '{{.Image}}' "hc-site-$ID" | xargs docker image inspect -f '{{.Size}}')
      echo "image_mb=$(size $((image / 1048576)))"
      if [ -n "$port" ]; then echo "status=$(http_status "hc-site-$ID" "$port" "$3" 2)"; fi
    fi
    if has_db; then
      echo "db_mb=$(size "$(as_root du -sm "$(docker volume inspect -f '{{.Mountpoint}}' "hc-db-$ID")" | cut -f 1)")"
    fi
    if [ -f "$ROOT/files/$ID.img" ]; then
      mount_files "$ID"
      echo "files_mb=$(size "$(df -Pm "$ROOT/files/$ID" | awk 'NR == 2 {print $3}')")"
    fi
    echo "site_mb=$(size "$(folder_mb "$DIR")")"
    ;;
  move-port) # <id>
    port=$(conf_port)
    [ -n "$port" ] || port=$(cat "$DIR/move.port" 2>/dev/null || true)
    echo "$port"
    ;;
  move-room) # on the new server
    echo "arch=$(uname -m)"
    a=$(free_mb "$(docker info -f '{{.DockerRootDir}}')")
    b=$(free_mb "$ROOT")
    echo "free_mb=$((a < b ? a : b))"
    ;;
  move-reach) # <id> <address> <port>, on the old server: can it reach the new one?
    from=$CADDY
    if ! has_web; then from=hc-gate-$ID; fi
    docker exec "$from" nc -z -w 8 "$3" "$4"
    ;;
  move-pack) # <id>, writes the folder of the site to stdout
    # Exact names, so that no file of a client ever matches.
    tar -C "$DIR" --anchored --no-wildcards --exclude=./src --exclude=./build.env --exclude=./git.env --exclude=./.update.lock --exclude=./public.new \
      --exclude=./files.new --exclude=./files.old --exclude=./version.new --exclude=./folders --exclude=./move.files --exclude=./move.now --exclude=./move.port \
      --exclude=./compose.new.yml --exclude=./compose.next.yml -I 'gzip -1' -cf - .
    ;;
  move-unpack) # <id>, reads it from stdin
    mkdir -p "$DIR"
    tar -xpzf - -C "$DIR" --no-same-owner
    # The very image that runs on the old server, whatever its name means today.
    sed -i "s|^    image: \".*\"\$|    image: \"hc-app-$ID\"|" "$DIR/compose.yml"
    ;;
  move-image) # <id>, writes the image that runs now to stdout
    docker tag "$(docker inspect -f '{{.Image}}' "hc-site-$ID")" "hc-app-$ID" >&2
    docker save "hc-app-$ID" | gzip -1
    ;;
  move-image-load) gunzip | docker load >&2 ;; # <id>
  move-certs) # <id> <host>..., writes the certificates of these hosts to stdout
    shift 2
    docker exec "$CADDY" sh -c 'cd /data/caddy/certificates 2>/dev/null || exit 3
      n=$#
      while [ "$n" -gt 0 ]; do
        for d in */"$1"; do [ ! -f "$d/$1.crt" ] || set -- "$@" "$d"; done
        shift
        n=$((n - 1))
      done
      [ "$#" -gt 0 ] || exit 3
      tar -cf - "$@"' sh "$@"
    ;;
  move-certs-load)
    ensure_caddy </dev/null >&2
    docker exec -i "$CADDY" sh -c 'mkdir -p /data/caddy/certificates && tar -xf - -C /data/caddy/certificates'
    ;;
  move-prepare) # <id> <subnet>, on the new server, after everything but the data arrived
    if has_web; then ensure_caddy; fi
    ensure_network "$3"
    if has_db; then start_db; fi
    if ! has_web; then
      compose up -d --no-deps --quiet-pull gate
      wait_gate
    fi
    ;;
  move-db-start) start_db ;; # <id>, the database of a suspended service
  move-files) # <id>, writes all files to stdout, and remembers what it saw
    files_snapshot >"$DIR/move.files"
    files_dump
    ;;
  move-files-names) files_list '%y %P\0' ;; # <id>
  move-files-changes) # <id>, writes what changed since "move-files" to stdout
    files_snapshot >"$DIR/move.now"
    LC_ALL=C comm -z -13 "$DIR/move.files" "$DIR/move.now" | cut -z -d ' ' -f 8- |
      as_root tar -C "$ROOT/files/$ID" --format=gnu --numeric-owner --no-recursion --null --verbatim-files-from -T - -I 'gzip -1' -cf -
    ;;
  move-files-prune) # <id>, reads the list of "move-files-names" and removes everything else
    cat >"$DIR/move.want"
    files_list '%y %P\0' | LC_ALL=C comm -z -13 "$DIR/move.want" - | cut -z -d ' ' -f 2- | in_files 'cd /to; xargs -0 -r rm -rf --'
    ;;
  move-files-load) in_files 'tar -xpzf - -C /to' ;; # <id>
  move-files-sum) files_sum ;;                     # <id>
  move-db-sum) db_sum | sha256sum ;;               # <id>
  move-drain) # <id>, on the old server, once Caddy sends new visitors away
    if has_web; then sleep 1; fi
    compose stop -t 10 "$(front)"
    ;;
  move-start) # <id> <port> <host> <status on the old server> <run|create>
    # Nobody can reach it yet, because Caddy knows it by another name.
    (umask 077 && sed "s/^    container_name: hc-site-$ID\$/&-next/" "$DIR/compose.yml" >"$DIR/compose.next.yml")
    FILE=$DIR/compose.next.yml
    for c in $(web_containers); do docker rm -f "$c" >/dev/null; done
    mount_files "$ID"
    if [ "$6" = create ]; then
      compose create --no-recreate web
      if has_db; then compose stop db; fi
      exit 0
    fi
    compose up -d --no-deps web
    wait_ready "$3" "hc-site-$ID-next"
    case $5 in
      5*) ;;
      *)
        case $(http_status "hc-site-$ID-next" "$3" "$4" 2) in
          5*)
            echo "the service answers with an error on the new server, and did not on the old one"
            shown docker logs --tail 50 "hc-site-$ID-next" || true
            exit 29
            ;;
        esac
        ;;
    esac
    if [ "$(docker inspect -f '{{.State.Running}} {{.RestartCount}}' "hc-site-$ID-next")" != "true 0" ]; then
      shown docker logs --tail 50 "hc-site-$ID-next" || true
      exit 27
    fi
    ;;
  move-open) # <id> <run|create>, on the new server: lets visitors in
    if has_web; then
      if docker inspect "hc-site-$ID-next" >/dev/null 2>&1; then
        docker rename "hc-site-$ID-next" "hc-site-$ID"
        # The visitors who wait are served from here on, as Caddy tries again every
        # 250 ms. A reload turns away those who still wait, so they go first.
        if [ "$3" = run ]; then sleep 4; fi
      fi
      activate_config
    elif [ "$3" = run ]; then
      compose start gate
      wait_gate
    else
      compose stop
    fi
    rm -f "$DIR/compose.next.yml" "$DIR/move.want"
    ;;
  move-return) # <id>, on the new server after a failed move: visitors who wait here go back
    docker rm -f "hc-return-$ID" >/dev/null 2>&1 || true
    for c in $(web_containers); do docker rm -f "$c" >/dev/null; done
    docker run -d --name "hc-return-$ID" --network "hc-net-$ID" --network-alias "hc-site-$ID" \
      -v "$DIR/return.caddy:/etc/caddy/Caddyfile:ro" caddy:2-alpine >/dev/null
    # Caddy tries again every 250 ms. Then they only wait for the old server.
    sleep 4
    ;;
  move-retire) # <id> <run|create>, on the old server: only forwards from here on
    rm -f "$DIR/move.files" "$DIR/move.now"
    if has_web; then
      # Requests that are still being answered here get time to finish.
      sleep 3
      compose stop -t 10
    else
      compose stop -t 10 db
      if [ "$3" = run ]; then
        compose start gate
        wait_gate
        gate_reload
      fi
    fi
    ;;
  files-export) # <id>, writes the files to stdout and stops the site first
    compose stop web >&2
    files_dump
    ;;
  files-backup) files_dump ;; # <id>, the same while the site keeps running
  files-import) # <id> <mb>, replaces the files with those from stdin
    if [ -f "$DIR/compose.yml" ]; then compose stop web </dev/null >&2 || true; fi
    files_load "$3"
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
