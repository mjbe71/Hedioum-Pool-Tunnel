#!/usr/bin/env bash
set -euo pipefail
test -n "${GITHUB_RUN_ID:-}"
work=$(mktemp -d)
binary="$work/hedioum"
CGO_ENABLED=0 go build -o "$binary" ./cmd/hedioum
foreign_binary="$work/hedioum-b19"
curl -fsSL --retry 2 -o "$foreign_binary" \
    https://raw.githubusercontent.com/mjbe71/Hedioum-Pool-Tunnel/dist/hedioum-tunnel-b19
printf '%s  %s\n' 54e292dd1face64a067621ba84faee92946a26359f9e9f45935d516f81f33231 "$foreign_binary" | sha256sum -c -
chmod 755 "$foreign_binary"
network=reverse-ci
cleanup() {
    status=$?
    if (( status != 0 )); then
        for c in hub-a hub-b foreign-a foreign-b front-proxy; do
            docker logs --tail 30 "$c" 2>&1 || true
        done
    fi
    docker rm -f front-proxy foreign-a foreign-b hub-a hub-b >/dev/null 2>&1 || true
    docker network rm "$network" >/dev/null 2>&1 || true
}
trap cleanup EXIT

python3 - "$work" <<'PY'
import json
from pathlib import Path
import secrets
import sys

root = Path(sys.argv[1])
a, b, second = (secrets.token_hex(32) for _ in range(3))

def config(name, value):
    location = root / name
    location.mkdir()
    (location / "hedioum.json").write_text(json.dumps(value))

def node(alias, port, token, source, bind, proxy=False):
    return dict(alias=alias, local_socks_port=port, socks_bind="0.0.0.0",
                socks_allow=["172.30.84.1/32"], min_connections=1, max_connections=8,
                reverse_listener=dict(bind=bind, allow=f"{source}/32", token=token,
                                      proxy_protocol=proxy))

def hub(address, token):
    return dict(address=address, token=token, pipes=3, dial_out_only=True)

config("hub-a", dict(role="iran", shared_reverse_auth=True, foreign_nodes=[
    node("foreign-a", 19001, a, "172.30.84.21", "127.0.0.1:18443", True),
    node("foreign-b", 19002, b, "172.30.84.22", "127.0.0.1:18443", True),
]))
config("hub-b", dict(role="iran", foreign_nodes=[
    node("foreign-a", 19001, second, "172.30.84.21", "172.30.84.12:18443"),
]))
config("foreign-a", dict(role="foreign", auth_token=secrets.token_hex(32),
                        reverse_hub=hub("172.30.84.11:443", a),
                        reverse_hubs={"secondary": hub("172.30.84.12:18443", second)}))
config("foreign-b", dict(role="foreign", auth_token=secrets.token_hex(32),
                        reverse_hub=hub("172.30.84.11:443", b)))
PY

cat >"$work/nginx.conf" <<'NGINX'
events {}
stream {
    server {
        listen 443;
        proxy_pass 127.0.0.1:18443;
        proxy_protocol on;
    }
}
NGINX
docker network create --subnet 172.30.84.0/24 "$network"
start() {
    local name=$1 ip=$2
    local executable=$binary
    if [[ $name == foreign-* ]]; then executable=$foreign_binary; fi
    docker run -d --name "$name" --network "$network" --ip "$ip" \
        -v "$executable:/hedioum:ro" -v "$work/$name:/etc/hedioum" \
        debian:12-slim /hedioum --foreground >/dev/null
}
start hub-a 172.30.84.11
start hub-b 172.30.84.12
docker run -d --name front-proxy --network container:hub-a \
    -v "$work/nginx.conf:/etc/nginx/nginx.conf:ro" nginx:1.27-alpine >/dev/null
start foreign-a 172.30.84.21
start foreign-b 172.30.84.22

function query() {
    curl --noproxy '' -fsS --max-time 5 --socks5-hostname "$1" \
        https://example.com/ -o /dev/null
}
function eventually() {
    local target=$1
    for _ in {1..20}; do
        if query "$target"; then
            echo "PASS reverse SOCKS at $target"
            return
        fi
        sleep 1
    done
    return 1
}

eventually 172.30.84.11:19001
eventually 172.30.84.11:19002
eventually 172.30.84.12:19001

admitted() {
    docker logs hub-a 2>&1 | grep -c 'reverse pipe admitted node=foreign-a'
}
before=$(admitted)
docker exec hub-a /hedioum speedtest --node foreign-a --seconds 3 --dir down &
speed_pid=$!
sleep 1
docker exec hub-a /hedioum reverse-retire --node foreign-a
wait "$speed_pid"
for _ in {1..20}; do
    [[ $(admitted) -gt "$before" ]] && break
    sleep 1
done
[[ $(admitted) -gt "$before" ]]
echo "PASS reverse speedtest survived graceful retirement and the replacement was admitted"
docker exec hub-a /hedioum speedtest --node foreign-a --seconds 2 --dir up
eventually 172.30.84.11:19001

docker stop foreign-a >/dev/null
if query 172.30.84.11:19001 || query 172.30.84.12:19001; then
    echo "The stopped foreign still carried traffic" >&2
    exit 1
fi
eventually 172.30.84.11:19002
docker start foreign-a >/dev/null
eventually 172.30.84.11:19001
eventually 172.30.84.12:19001
