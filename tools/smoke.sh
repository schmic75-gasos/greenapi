# Projde všechny adresy API. Použití: sh smoke.sh http://127.0.0.1:8091
U=$1
i=0; until curl -s -m 5 $U/v1/status | awk '/"routing":true/{f=1} END{exit !f}'; do i=$((i+1)); [ $i -gt 40 ] && { echo "server neběží"; exit 1; }; sleep 1; done
g(){ echo "## $*" | cut -c1-150; a=$1; shift; curl -s -m 30 -w '\n   [%{http_code} %{time_total}s]\n' -G "$U$a" "$@" | cut -c1-${W:-420}; }
g /v1/status
for q in 'Koterovská 43 Plzeň' 'koterovska 43' 'Plzen' 'namesti republiki plzen' 'domazlice' 'zoo plzeň' 'Klatovy Masarykova 100'; do echo "## $q"; curl -s -m 30 -G $U/v1/search --data-urlencode "q=$q" -d limit=3 -w '\n%{time_total}s\n' | node -e 'const l=require("fs").readFileSync(0,"utf8").trim().split("\n");for(const x of JSON.parse(l[0]).results)console.log("  ",x.label,"|",x.kind,x.lat,x.lon,x.score);console.log("  ",l.at(-1))'; done
g /v1/suggest --data-urlencode 'q=náměs' -d 'lat=49.747&lon=13.377&limit=3'
g /v1/reverse -d 'lat=49.7380&lon=13.3920'
W=900 g /v1/route -d 'points=49.7475,13.3776;49.4405,12.9305&geometry=none'
g '/route/v1/driving/13.3776,49.7475;12.9305,49.4405'
g /v1/matrix -d 'from=49.7475,13.3776;49.4405,12.9305;49.395,13.295&profile=bike'
W=300 g /v1/reach -d 'lat=49.7475&lon=13.3776&minutes=5,10&profile=foot'
for q in 'kavárny v Plzni otevřené v 18:00' 'lékárna v Domažlicích' 'čerpací stanice na trase z Plzně do Domažlic max 3 min' 'hospody do 10 minut pěšky od Klatovy' 'restaurace u Klatov'; do echo "## $q"; curl -s -m 30 -G $U/v1/ask --data-urlencode "q=$q" -w '\n%{time_total}s' | node -e 'const l=require("fs").readFileSync(0,"utf8").trim().split("\n");const j=JSON.parse(l[0]);console.log("  ",j.error||j.understood,j.results?.length,"|",(j.results||[]).slice(0,3).map(x=>x.label).join(" • "),l.at(-1))'; done
g /v1/changes -d 'from=48h&limit=2'
g /v1/history/way/1112691992
g /api/interpreter --data-urlencode 'data=nwr["amenity"="cafe"](reach:foot,600,49.7475,13.3776);out count;'
g /api/interpreter --data-urlencode 'data=[date:"2026-12-17T12:00:00Z"];way["highway"](49.7,13.3,49.8,13.5);out count;'
g /api/interpreter --data-urlencode 'data=node[amenity=cafe'
g /v1/along -d 'points=49.7475,13.3776;49.4405,12.9305&tags=amenity=fuel&detour=120&limit=2'
g '/search?format=json' --data-urlencode 'q=Klatovy' -d limit=1
