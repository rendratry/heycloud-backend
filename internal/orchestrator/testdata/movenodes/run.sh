#!/bin/sh
# Runs TestLiveMove on two servers that are containers on this machine:
#
#   sh internal/orchestrator/testdata/movenodes/run.sh [<test pattern>]
#
# It needs Docker with privileged containers and Go, takes about 5 minutes and
# removes what it made. The nodes get their images from a registry next to them.
set -eu
here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/../../../.." && pwd)
work=$(mktemp -d)
clean() {
  docker rm -fv hc-move-registry hc-move-old hc-move-new >/dev/null 2>&1 || true
  docker volume rm hc-move-old hc-move-new >/dev/null 2>&1 || true
  rm -rf "$work"
}
trap clean EXIT
trap 'exit 1' INT TERM
address() { docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "$1"; }

docker build -q --network host --build-arg "http_proxy=${HTTP_PROXY:-}" --build-arg "https_proxy=${HTTPS_PROXY:-}" -t hc-move-node "$here"
docker run --rm -v "$work:/work" hc-move-node sh -c 'cd /work
  ssh-keygen -q -t ed25519 -N "" -f key
  openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes -days 30 -subj "/CN=Move test" \
    -addext "keyUsage=critical,keyCertSign,cRLSign" -keyout root.pem -out root.crt 2>/dev/null
  openssl ec -in root.pem -out root.key 2>/dev/null
  chown '"$(id -u):$(id -g)"' *'

docker run -d --name hc-move-registry -p 127.0.0.1:5055:5000 registry:2 >/dev/null
registry=127.0.0.1:5055
mkdir "$work/caddy" "$work/app"
# The Caddy of a real node trusts the public authorities, this one also ours.
cp "$work/root.crt" "$work/caddy/"
printf 'FROM caddy:2-alpine\nCOPY root.crt /tmp/\nRUN cat /tmp/root.crt >>/etc/ssl/certs/ca-certificates.crt\n' >"$work/caddy/Dockerfile"
docker build -q -t "$registry/library/caddy:2-alpine" "$work/caddy"
(cd "$root" && CGO_ENABLED=0 go build -o "$work/app/moveapp" ./internal/orchestrator/testdata/moveapp)
printf 'FROM caddy:2-alpine\nCOPY moveapp /\nENTRYPOINT ["/moveapp"]\nCMD []\n' >"$work/app/Dockerfile"
docker build -q -t "$registry/moveapp" "$work/app"
for image in nginx:alpine mysql:8.4 mariadb:11.8 postgres:18 valkey/valkey:9; do
  docker image inspect "$image" >/dev/null 2>&1 || docker pull -q "$image"
  case $image in */*) to=$image ;; *) to=library/$image ;; esac
  docker tag "$image" "$registry/$to"
  docker push -q "$registry/$to"
done
docker push -q "$registry/library/caddy:2-alpine"
docker push -q "$registry/moveapp"

inside=$(address hc-move-registry):5000
for node in hc-move-old hc-move-new; do
  docker run -d --privileged --name "$node" -e "REGISTRY=$inside" -v "$node:/var/lib/docker" -v /opt/heycloud "$(docker image inspect -f '{{.Id}}' hc-move-node)" >/dev/null
  docker exec -i "$node" sh -c 'umask 077; cat >/root/.ssh/authorized_keys' <"$work/key.pub"
  # Both use the same root, so that a visitor can check either of them.
  until docker exec "$node" docker volume create heycloud-caddy-data >/dev/null 2>&1; do sleep 1; done
  local=/var/lib/docker/volumes/heycloud-caddy-data/_data/caddy/pki/authorities/local
  docker exec "$node" mkdir -p "$local"
  for f in root.crt root.key; do docker exec -i "$node" sh -c "cat >$local/$f" <"$work/$f"; done
done

cd "$root"
# Go reads SSL_CERT_FILE once, so the modules have to be there already.
go test -c -o "$work/move.test" ./internal/orchestrator
cd internal/orchestrator
TEST_MOVE_NODES=$(address hc-move-old),$(address hc-move-new) TEST_MOVE_KEY=$work/key TEST_MOVE_IMAGE=$inside/moveapp \
  SSL_CERT_FILE=$work/root.crt "$work/move.test" -test.v -test.timeout 20m -test.run "${1:-TestLiveMove}"
