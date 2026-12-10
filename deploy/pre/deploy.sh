#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")"

site=/etc/nginx/conf.d/43chat-im-pre.conf
exec 9>/run/lock/43chat-im-pre-deploy.lock
flock -n 9
if [[ -L $site || ( -e $site && "$(head -n1 "$site")" != "$(head -n1 nginx-im.conf)" ) ]]; then
    echo "Unmanaged Nginx site: $site" >&2
    exit 1
fi

env_file=../../pre-release.env
if [[ ! -f $env_file ]]; then env_file=.env; fi

docker compose --env-file "$env_file" -p im-server-pre -f compose.yml -f compose.mindlink.yml up -d --wait --wait-timeout 120 im-server
health() {
    [[ "$(curl --noproxy '*' -sS --max-time 4 -o /dev/null -w '%{http_code}' "$@")" == 200 ]]
}
health http://127.0.0.1:19103/health

# Keep temporary files outside the *.conf include, on the same filesystem.
tmp=$(mktemp -d /etc/nginx/conf.d/.43chat-im-pre.XXXXXX)
pending=false
finish() {
    result=$?
    trap - EXIT
    if $pending; then
        if [[ -f $tmp/previous ]]; then
            mv -f "$tmp/previous" "$site"
        else
            rm -f "$site"
        fi
        nginx -t && systemctl reload nginx || { echo "Nginx rollback needs attention" >&2; exit 1; }
    fi
    rm -r "$tmp"
    exit "$result"
}
trap finish EXIT
trap 'exit 1' HUP INT TERM
if ! cmp -s nginx-im.conf "$site"; then
    if [[ -f $site ]]; then cp -p "$site" "$tmp/previous"; fi
    install -m 0644 nginx-im.conf "$tmp/new"
    pending=true
    mv -f "$tmp/new" "$site"
fi
if ! nginx -t >"$tmp/test" 2>&1 || grep -Eq 'conflicting server name "(im-pre|wsim-pre)\.43chat\.cn"' "$tmp/test"; then
    cat "$tmp/test" >&2
    exit 1
fi
systemctl reload nginx
for attempt in {1..10}; do
    if health -H 'Host: wsim-pre.43chat.cn' http://127.0.0.1/health; then
        pending=false
        exit 0
    fi
    sleep 1
done
echo "Origin WebSocket health route did not return 200" >&2
exit 1
