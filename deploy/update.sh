#!/bin/sh
# Sestaví program pro Linux, nahraje ho na stack a restartuje. Data zůstanou.
# Použití: sh deploy/update.sh "ssh -F ~/.ssh/config muj-server" [složka se stackem]
set -e
cd "$(dirname "$0")/.."
go vet . && go test . 
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags='-s -w' -o dist/greenapi .
cp deploy/run.sh dist/run.sh && chmod 755 dist/greenapi dist/run.sh
tar czf - -C dist greenapi run.sh | $1 "sh -c 'set -e; cd ${2:-/srv/stack}; mkdir -p app.new data; tar xzf - --no-same-owner -C app.new; mv -f app.new/greenapi app/greenapi; mv -f app.new/run.sh app/run.sh; rmdir app.new; docker compose restart green'"
