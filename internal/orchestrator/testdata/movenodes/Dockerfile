# A server with its own Docker, as a VPS has.
FROM docker:29-dind AS docker
FROM ubuntu:24.04
ARG http_proxy
ARG https_proxy
RUN apt-get update -q && DEBIAN_FRONTEND=noninteractive apt-get install -y -q openssh-server openssl e2fsprogs iproute2 iptables ca-certificates util-linux kmod >/dev/null
COPY --from=docker /usr/local/bin/ /usr/local/bin/
COPY --from=docker /usr/local/libexec/docker/cli-plugins /usr/local/libexec/docker/cli-plugins
RUN mkdir -p /run/sshd /opt/heycloud && install -d -m 700 /root/.ssh
CMD ["sh", "-c", "dockerd --storage-driver=overlay2 --registry-mirror=http://$REGISTRY --insecure-registry=$REGISTRY >/var/log/dockerd.log 2>&1 & exec /usr/sbin/sshd -D -e"]
