#!/bin/sh
# Při prvním spuštění stáhne a naimportuje Česko, pak už jen slouží a každou minutu se aktualizuje.
set -e
SRC=https://download.openstreetmap.fr
seq() { sed -n 's/^sequenceNumber=//p' /data/state.txt; }
get() {
  wget -q -O /data/state.txt $SRC/extracts/europe/czech_republic.state.txt
  wget -c -q -O /data/cz.osm.pbf $SRC/extracts/europe/czech_republic-latest.osm.pbf
}
authors() { GOMAXPROCS=1 GOMEMLIMIT=500MiB /app/greenapi users /data/cz.osm.pbf /data "$(seq)"; }
if ! ls /data/seg-*/meta.json >/dev/null 2>&1; then
  rm -rf /data/seg-* /data/history.* /data/users.*
  get
  TS=$(sed -n 's/^timestamp=//p' /data/state.txt | tr -d '\\')
  /app/greenapi import /data/cz.osm.pbf /data "$(seq)" "$TS" $SRC/replication/europe/czech_republic/minute
  authors
  rm -f /data/cz.osm.pbf
elif [ ! -f /data/users.json ]; then # jména autorů se doplní na pozadí, server mezitím běží
  (get && authors; rm -f /data/cz.osm.pbf) &
fi
exec /app/greenapi front /data
