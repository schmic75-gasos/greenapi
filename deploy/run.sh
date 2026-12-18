#!/bin/sh
# Při prvním spuštění stáhne a naimportuje Česko, pak už jen slouží a každou minutu se aktualizuje.
set -e
SRC=https://download.openstreetmap.fr
if ! ls /data/seg-*/meta.json >/dev/null 2>&1; then
  rm -rf /data/seg-* /data/history.*
  wget -q -O /data/state.txt $SRC/extracts/europe/czech_republic.state.txt
  wget -c -q -O /data/cz.osm.pbf $SRC/extracts/europe/czech_republic-latest.osm.pbf
  SEQ=$(sed -n 's/^sequenceNumber=//p' /data/state.txt)
  TS=$(sed -n 's/^timestamp=//p' /data/state.txt | tr -d '\\')
  /app/greenapi import /data/cz.osm.pbf /data "$SEQ" "$TS" $SRC/replication/europe/czech_republic/minute
  rm -f /data/cz.osm.pbf
fi
exec /app/greenapi serve /data
