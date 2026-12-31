# Looks for crypto miners in client containers, and blocks the way to mining
# pools. Runs as root on a node, in /opt/heycloud/guard, through "node.sh guard".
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
{
  cat <<NFT
add table inet heycloud_guard
add set inet heycloud_guard pools { type ipv4_addr; }
add set inet heycloud_guard pool_attempts { type ipv4_addr . ipv4_addr; size 65535; flags dynamic,timeout; timeout 15m; }
add set inet heycloud_guard port_attempts { type ipv4_addr . inet_service; size 65535; flags dynamic,timeout; timeout 15m; }
add chain inet heycloud_guard forward { type filter hook forward priority -10; policy accept; }
flush chain inet heycloud_guard forward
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
NFT
} >rules.nft
# Without the firewall the rest still runs, and the scan ends as failed.
failed=0
nft -f rules.nft || failed=1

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
