#!/bin/sh
# Sestaví program, nahraje ho na stack a vymění verzi bez výpadku. Data zůstanou.
# Použití: sh deploy/update.sh "ssh -F ~/.ssh/config muj-server" [složka se stackem] [kontejner]
# Po změně run.sh nebo front.go je potřeba celý restart: RESTART=1 sh deploy/update.sh …
set -e
cd "$(dirname "$0")/.."
go vet . && go test .
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags='-s -w' -o dist/greenapi .
cp deploy/run.sh dist/run.sh && chmod 755 dist/greenapi dist/run.sh
DIR=${2:-/srv/stack}; BOX=${3:-stack-green-1}
tar czf - -C dist greenapi run.sh | $1 "sh -c 'set -e; cd $DIR; mkdir -p app.new data; tar xzf - --no-same-owner -C app.new; cp app/greenapi app/greenapi.prev; mv -f app.new/greenapi app/greenapi; mv -f app.new/run.sh app/run.sh; rmdir app.new'"
if [ -n "$RESTART" ]; then
  $1 "sh -c 'cd $DIR && docker compose restart green'" < /dev/null
  exit
fi
if ! $1 "docker exec $BOX grep -q front /proc/1/cmdline" < /dev/null; then
  echo "Server ještě neumí výměnu bez výpadku. Pokud výpadek nevadí, spusť to znovu s RESTART=1."; exit 1
fi
{
  N=$($1 "docker logs $BOX 2>&1" < /dev/null | awk '/výměna verze hotová/{n++} END{print n+0}')
  $1 "docker kill -s HUP $BOX" < /dev/null > /dev/null
  while :; do
    L=$($1 "docker logs --since 20m $BOX 2>&1" < /dev/null)
    [ "$($1 "docker logs $BOX 2>&1" < /dev/null | awk '/výměna verze hotová/{n++} END{print n+0}')" -gt "$N" ] && { echo "Vyměněno bez výpadku."; break; }
    case "$L" in *"nová verze se nerozběhla"*) echo "$L" | tail -15; echo "Nová verze neběží, zůstala stará."; exit 1;; esac
    sleep 5
  done
}
