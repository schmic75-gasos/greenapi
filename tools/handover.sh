#!/bin/sh
# Výměna verze pod nepřetržitým provozem: shodná verze, rozbitá verze a pád. sh tools/handover.sh složka_s_daty (pracuje s kopií)
cd "$(dirname "$0")/.."; D=$(mktemp -d); F=
trap '[ -n "$F" ] && kill $F 2>/dev/null; rm -rf "$D"' EXIT
cp -r "$1" $D/data && cp greenapi $D/bin
ADDR=127.0.0.1:8092 RATE_PER_MIN=0 FOLLOW=1 GREEN_BIN=$D/bin ./greenapi front $D/data > $D/log 2>&1 < /dev/null & F=$!
node tools/handover.mjs $D $F < /dev/null; H=$?
grep -E 'výměn|dál běží|skončil|připravené|načtené|uložený' $D/log 2>/dev/null | tail -22 || awk '/výměn|dál běží|skončil|připravené|načtené|uložený/' $D/log | tail -22
exit $H
