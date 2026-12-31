# Runs on a VPS node through "sh -s". Usage: node.sh <command> <id> [args]
# Needs Docker with the compose plugin, and write access to /opt/heycloud.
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

wait_ready() {
  n=0
  until docker exec "$CADDY" nc -z -w 2 "hc-site-$ID" "$1" >/dev/null 2>&1; do
    n=$((n + 1))
    if [ "$n" -ge 30 ]; then
      echo "the container did not open port $1 in time; last output:"
      docker logs --tail 30 "hc-site-$ID" 2>&1 || true
      return 1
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
  provision) # <id> <subnet> <port> <git url or empty>
    if [ -n "$5" ]; then
      rm -rf "$DIR/public.new"
      docker run --rm --user "$(id -u):$(id -g)" -e HOME=/tmp -e GIT_TERMINAL_PROMPT=0 -v "$DIR:/out" \
        alpine/git clone --depth 1 -- "$5" /out/public.new 2>&1
      rm -rf "$DIR/public.new/.git" "$DIR/public"
      mv "$DIR/public.new" "$DIR/public"
    fi
    ensure_caddy
    ensure_network "$3"
    compose pull --quiet
    compose up -d --force-recreate --remove-orphans
    wait_ready "$4"
    activate_config
    ;;
  restart) # <id> <port>
    compose restart
    wait_ready "$3"
    ;;
  suspend)
    activate_config
    compose stop
    ;;
  unsuspend) # <id> <port>
    compose start
    wait_ready "$3"
    activate_config
    ;;
  teardown)
    rm -f "$CONF" "$CONF.new"
    reload_caddy || true
    [ -f "$DIR/compose.yml" ] && compose down
    docker network disconnect "hc-net-$ID" "$CADDY" 2>/dev/null || true
    docker network rm "hc-net-$ID" >/dev/null 2>&1 || true
    rm -rf "$DIR"
    ;;
  *)
    echo "unknown command: $CMD"
    exit 64
    ;;
esac
