# Looks for crypto miners in client containers, and blocks the way to mining
# pools and to the network around the server. Runs as root on a node, in /opt/heycloud/guard, through "node.sh guard".
# "containers" lists the clients' containers and "pools" the addresses to block.
#
# Prints one line per finding, with tabs in between:
#   hit <container> <kind> <what>
#   net <client address> <port|pool> <port or address> <packets>
# and "done" at the end. Names of processes are chosen by clients, so nothing
# is printed before clean() went over it.
set -eu

# --- Firewall ---------------------------------------------------------------
# A table of our own: Docker rebuilds its rules, and they differ by version.
# Ports that mining pools use and other services hardly do. "port" only counts
# attempts, because the port alone proves nothing.
PORTS="3333-3336, 4444, 5555-5556, 7777-7778, 10128-10130, 14433, 14444, 20128, 45560, 45700"
CLIENT="ip saddr 10.64.0.0/10 ip daddr != 10.64.0.0/10 ct direction original"
# Clients choose what runs in containers, and which address Git reads. Neither
# may reach the private network of the provider, other servers in it, or the
# metadata service at 169.254.169.254, which can hand out credentials. Only DNS
# is open, because the resolver of a provider often has such an address.
PRIVATE="0.0.0.0/8, 10.0.0.0/8, 100.64.0.0/10, 127.0.0.0/8, 169.254.0.0/16, 172.16.0.0/12, 192.168.0.0/16, 198.18.0.0/15, 224.0.0.0/3"
{
  cat <<NFT
add table inet heycloud_guard
add set inet heycloud_guard pools { type ipv4_addr; }
add set inet heycloud_guard pool_attempts { type ipv4_addr . ipv4_addr; size 65535; flags dynamic,timeout; timeout 15m; }
add set inet heycloud_guard port_attempts { type ipv4_addr . inet_service; size 65535; flags dynamic,timeout; timeout 15m; }
add chain inet heycloud_guard forward { type filter hook forward priority -10; policy accept; }
add chain inet heycloud_guard input { type filter hook input priority -10; policy accept; }
add chain inet heycloud_guard private
flush chain inet heycloud_guard forward
flush chain inet heycloud_guard input
flush chain inet heycloud_guard private
NFT
  # Without an answer from DNS the last known addresses stay.
  if [ -s pools ]; then
    echo "flush set inet heycloud_guard pools"
    echo "add element inet heycloud_guard pools { $(paste -sd, pools) }"
  fi
  # Counting and refusing are two rules, so that a full set still refuses.
  cat <<NFT
add rule inet heycloud_guard forward $CLIENT ip daddr @pools update @pool_attempts { ip saddr . ip daddr counter }
add rule inet heycloud_guard forward $CLIENT ip daddr @pools reject
add rule inet heycloud_guard forward $CLIENT tcp dport { $PORTS } update @port_attempts { ip saddr . tcp dport counter }
add rule inet heycloud_guard forward $CLIENT tcp dport { $PORTS } reject with tcp reset
add rule inet heycloud_guard forward $CLIENT jump private
add rule inet heycloud_guard forward iifname "docker0" oifname != "docker0" ct direction original jump private
# A website on this same server: its public address was translated already.
add rule inet heycloud_guard private ct status dnat return
add rule inet heycloud_guard private meta l4proto { tcp, udp } th dport 53 return
add rule inet heycloud_guard private ip daddr { $PRIVATE } reject
# Mail servers accept spam on this port from anyone, and then block the address
# of the server. Mail services for applications use 587 or 465.
add rule inet heycloud_guard private tcp dport 25 reject with tcp reset
# The server itself: only what visitors can reach too, and never SSH.
add rule inet heycloud_guard input ip saddr 10.64.0.0/10 ct state new tcp dport != { 53, 80, 443, 20000-29999 } reject with tcp reset
add rule inet heycloud_guard input ip saddr 10.64.0.0/10 ct state new udp dport != { 53, 443 } reject
NFT
} >rules.nft
# Without the firewall the rest still runs, and the scan ends as failed.
failed=0
nft -f rules.nft || failed=1

# Brings the rules back at the start of the server, before any container runs.
unit=/etc/systemd/system/heycloud-guard.service
if [ -d /run/systemd/system ] && [ ! -f "$unit" ]; then
  cat >"$unit" <<UNIT
[Unit]
Description=Hey Cloud firewall for client containers
Before=docker.service
RequiresMountsFor=$PWD

[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=$(command -v nft) -f $PWD/rules.nft

[Install]
WantedBy=multi-user.target
UNIT
  { systemctl daemon-reload && systemctl enable heycloud-guard.service; } >/dev/null 2>&1 || rm -f "$unit"
fi

for kind in pool port; do
  { nft -n list set inet heycloud_guard "${kind}_attempts" || true; } | tr ',{' '\n\n' |
    awk -v kind="$kind" '$2 == "." { for (i = 4; i < NF; i++) if ($i == "packets") print "net\t" $1 "\t" kind "\t" $3 "\t" $(i + 1) }'
done

# --- Processes --------------------------------------------------------------
NAMES='^(xmrig.*|xmr-stak.*|minerd|cpuminer.*|ccminer|cgminer|bfgminer|sgminer|ethminer|nbminer|lolminer|phoenixminer|teamredminer|srbminer.*|nanominer|wildrig.*|minergate.*|hellminer|nheqminer|kdevtmpfsi|kinsing|p2pool)$'
WORDS='stratum[12]?(\+[a-z]+)?://[^ "]*|--donate-level|--randomx-[a-z-]+|(--algo|--coin|-a)[= ](rx|cn|cn-[a-z]+|argon2)/[a-z0-9]+|[a-z0-9.-]*(supportxmr\.com|moneroocean\.stream|hashvault\.pro|nanopool\.org|2miners\.com|herominers\.com|woolypooly\.com|unmineable\.com|nicehash\.com|minexmr\.com|c3pool\.(com|org)):[0-9]+'
# Text inside the program itself, which stays when it gets another name.
MARKS='stratum\+(tcp|ssl)://|mining\.(subscribe|authorize)|randomx_(create_vm|calculate_hash)|cryptonight|xmrig'

clean() { tr -cd '[:alnum:]._:/+@ =\n-' | cut -c1-150; }

# "containers" has "<id> <name>" of what runs. Gives "<pid> <id> <name>".
grep -sHoE '[0-9a-f]{64}' /proc/[0-9]*/cgroup |
  awk 'NR == FNR { name[$1] = $2; next } { split($0, p, "[/:]"); if (p[5] in name && !seen[p[3]]++) print p[3], p[5], name[p[5]] }' containers - >pids

files() { awk -v f="$1" '{ print "/proc/" $1 "/" f }' pids; }
# Turns "/proc/<pid>/...:<match>" into a finding of the container.
report() {
  clean | awk -v kind="$1" 'NR == FNR { name[$1] = $3; next } { split($0, p, "/"); sub("^/proc/[0-9]+/[a-z]+:", ""); if (p[3] in name && $0 != "" && !seen[name[p[3]] $0]++) print "hit\t" name[p[3]] "\t" kind "\t" $0 }' pids -
}

if [ -s pids ]; then
  files comm | xargs grep -sHiE "$NAMES" | report process || true
  files cmdline | xargs grep -saozHiE "$WORDS" | tr '\0' '\n' | report command || true
  files environ | xargs grep -saozHiE "$WORDS" | tr '\0' '\n' | report setting || true
fi

# Every program is read once, and again when it changes. "programs" remembers
# "<container id> <file> <mark or ->".
touch programs
awk 'NR == FNR { runs[$1]; next } $1 in runs' containers programs >programs.new
files exe | xargs -r stat -L -c '%n %d:%i:%s:%Z' 2>/dev/null >exes || true
awk 'NR == FNR { id[$1] = $2; next } { split($1, p, "/"); k = id[p[3]] " " $2; if (!seen[k]++) print $1, k }' pids exes |
  while read -r path id file; do
    if grep -q "^$id $file " programs.new; then continue; fi
    # A container that stopped in the meantime is not remembered as clean.
    mark=$(head -c 200000000 "$path" 2>/dev/null | grep -aoiE -m1 "$MARKS" | head -n1 | clean) || true
    if [ -e "$path" ]; then echo "$id $file ${mark:--}" >>programs.new; fi
  done
mv programs.new programs
awk 'NR == FNR { name[$1] = $2; next } $3 != "-" && !seen[$1 $3]++ { print "hit\t" name[$1] "\tprogram\t" $3 }' containers programs

echo done
exit "$failed"
