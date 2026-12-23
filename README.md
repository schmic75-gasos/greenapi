# GreenAPI

Jedno API nad daty OpenStreetMap pro celé Česko: dotazy v Overpass QL, adresy, trasy, dosažitelnost i historie změn. Jeden program v Go bez jediné cizí knihovny, bez databáze, s daty aktualizovanými každou minutu.

**Vyzkoušej:** https://green.zdvac.cz · **Dokumentace API:** https://green.zdvac.cz/docs

```sh
# otázka běžnou češtinou (pevná pravidla, žádná AI)
curl -G https://green.zdvac.cz/v1/ask --data-urlencode 'q=kavárny v Plzni otevřené v 18:00'

# čerpací stanice po cestě se zajížďkou do 3 minut
curl 'https://green.zdvac.cz/v1/along?points=49.7475,13.3776;50.0875,14.4213&tags=amenity=fuel&detour=180'

# Overpass QL s rozšířením: kavárny do 10 minut chůze
curl https://green.zdvac.cz/api/interpreter --data-urlencode \
  'data=[out:geojson];nwr["amenity"="cafe"](reach:foot,600,50.0875,14.4213);out;'
```

Web k tomu umí přehrát změny v čase, sledovat je živě, porovnat mapu s minulostí, najít místa k opravě s odkazem do editoru a plánovat trasu se zastávkami.

## Čím se liší

- **Data jsou uložená jednou.** Dotazy, adresy i trasy čtou stejný soubor, takže jdou spojit v jednom dotazu.
- **Pořadí objektu je jeho poloha.** Tagy, text i ID sdílejí jediný komprimovaný index a „tag ve výřezu“ je skok na jedno místo.
- **Trasy se opravují za chodu.** Změna silnice přepočítá jen její buňku sítě, ne celý graf.
- **Statistiky se neplánují, ale udržují.** Každá změna odečte starou a přičte novou hodnotu, jednou denně se vše pro kontrolu spočítá znovu.
- **Historie je součástí.** Od spuštění serveru se ukládá stará i nová podoba každého změněného objektu.

Podrobně v [docs/architektura.md](docs/architektura.md).

## Co umí

| Adresa | Funkce |
|---|---|
| `/v1/query`, `/api/interpreter` | Overpass QL, výstup JSON, GeoJSON, XML, CSV |
| `/v1/search`, `/v1/suggest`, `/v1/reverse` | Adresy a místa, překlepy, našeptávání |
| `/v1/near`, `/v1/ask` | Nejbližší místa, otázky česky, otevírací doba |
| `/v1/route`, `/v1/matrix`, `/v1/reach`, `/v1/along` | Trasy autem, na kole a pěšky s přes 20 parametry (čemu se vyhnout, kopce, rozměry vozidla, bez bariér, varianty), matice, dosah, místa podél trasy |
| `/v1/stats`, `/v1/stats/rank`, `/v1/stats/trend` | Statistiky krajů, okresů, obcí i jejich částí: km a povrchy cest, krajina, budovy, kvalita dat, vývoj |
| `/v1/tags`, `/api/4/…` | České taginfo: klíče, hodnoty, kombinace, co přibývá, možné překlepy |
| `/v1/changes`, `/v1/feed`, `/v1/history`, `/v1/object?at=` | Změny v oblasti, odběr RSS, verze objektu, stav k času |
| `/v1/transit`, `/v1/departures`, `/v1/stops` | Spojení vlakem a MHD, odjezdy a zastávky podle jízdních řádů |
| `/v1/elevation` | Nadmořská výška a profil |
| `/v1/quality`, `/v1/weekly` | Skóre mapování obcí v čase, týdenní přehled |
| `/v1/qa` | Místa k ověření: chybějící údaje, překlepy, nenapojené a křížící se cesty, dvojitá místa |
| `/openapi.json` | Strojový popis API |
| `/search`, `/reverse`, `/route/v1/…` | Základní tvar odpovědí Nominatimu a OSRM |

## Naměřeno

Celé Česko na serveru se 2 vCPU a 4 GB RAM, 18. 12. 2026. Čas zpracování na serveru bez sítě, 60 náhodných neopakovaných dotazů od každého druhu (`tools/bench.mjs`):

| Dotaz | Medián | 95 % do |
|---|---|---|
| Overpass QL, tag ve výřezu | 0,2 ms | 0,6 ms |
| Overpass QL, okolí množiny objektů | 0,5 ms | 1,7 ms |
| Nejbližší místo | 0,8 ms | 1,6 ms |
| Zpětná adresa | 1,0 ms | 1,9 ms |
| Adresa | 1,5 ms | 8,1 ms |
| Adresa s překlepem | 5,9 ms | 10,9 ms |
| Našeptávání | 16,4 ms | 36,7 ms |
| Dosah 10 minut pěšky | 0,7 ms | 1,8 ms |
| Trasa autem | 20,4 ms | 73,8 ms |
| Trasa pěšky | 61,8 ms | 258 ms |

Import 15,7 milionu objektů a 99,5 milionu uzlů trval 5 min 38 s, data zabírají 2,3 GB na disku a paměť haldy je zhruba 1,2 až 1,7 GB. **Přímé srovnání rychlosti s Overpassem, Nominatimem a Valhallou na stejném stroji zatím neexistuje**, kdo ho udělá, je vítán.

## Ověření správnosti

- Minutové změny: výsledky živé vrstvy a sloučeného segmentu se porovnávají na stejných dotazech, včetně geometrie 147 tisíc silnic.
- Statistiky: test porovnává průběžné hodnoty po skutečných minutových změnách s výpočtem od nuly, musí sedět do jedné.
- Vlastní přání u tras: náhodné kombinace parametrů dávají stejnou cenu jako úplné prohledání sítě.
- Spojení: náhodné jízdní řády (půlnoc, výjimky, předjíždění) se porovnávají se zkoušením všech spojů hrubou silou.
- Trasy: test porovnává náhodné dvojice s obyčejným Dijkstrou, a to i po změně stovek silnic proti síti postavené od nuly.
- Dotazy: `tools/compare.mjs` srovnává počty s veřejným Overpassem. Z deseti složitých dotazů jich osm vyšlo přesně stejně. Zbylé dva se liší jen o objekty mimo Česko.
- Trasy proti veřejnému OSRM: šest zkoušených tras má čas do 3 minut, délka se u jedné liší kvůli jiné volbě silnice.

## Co neumí

- Jen Česko. Segment pojme 67 milionů objektů, na planetu to nestačí.
- Z Overpass QL chybí `timeline`, `retro`, `localize` a `user_touched`.
- Hromadné výpadky zdroje dat zdrží aktualizace. Hlavní jsou minutové změny OSM France, při zpoždění přes 3 minuty se použije planet.openstreetmap.org oříznutý na Česko.
- Jízdní řády neznají zpoždění a výluky oznámené na poslední chvíli.
- Trasy neznají provoz ani zákazy odbočení vedené přes cestu místo uzlu.
- `[date:]` a `/v1/changes` sahají jen ke spuštění serveru. Starší verze jednotlivých objektů se berou z OSM API.

Je to mladý projekt. Chyby a nápady patří do [Issues](https://github.com/schmic75-gasos/greenapi/issues).

## Knihovna a vložení do webu

```js
import { GreenAPI } from 'https://green.zdvac.cz/lib/greenapi.mjs';
const trasa = await new GreenAPI().route([[49.7475, 13.3776], [49.44, 12.93]], { profile: 'bike', avoid: ['main', 'unpaved'] });
```

```python
# curl -O https://green.zdvac.cz/lib/greenapi.py
from greenapi import GreenAPI
trasa = GreenAPI().route([(49.7475, 13.3776), (49.44, 12.93)], profile="bike", avoid="main,unpaved")
```

```html
<script src="https://green.zdvac.cz/embed.js" data-co="trasa" data-from="Plzeň" data-to="Klatovy"></script>
```

## MCP pro AI agenty

`https://green.zdvac.cz/mcp` je server Model Context Protocol (Streamable HTTP). Nástroje se tvoří z `web/api.json`, takže odpovídají dokumentaci, a volají běžné API včetně limitů a klíčů.

```sh
claude mcp add --transport http greenapi https://green.zdvac.cz/mcp
```

## API klíče

Nepovinné. Bez klíče platí limit na adresu IP (`RATE_PER_MIN`), s klíčem v hlavičce `X-API-Key` limit klíče. V `data/keys.json` jsou jen otisky klíčů, server soubor načte znovu do 15 s po změně. Spotřeba po dnech je v `data/usage.json` a na `/v1/usage`.

```sh
docker compose exec green /app/greenapi key add /data jmeno 3000   # vypíše klíč, jen jednou
docker compose exec green /app/greenapi key list /data
docker compose exec green /app/greenapi key disable /data jmeno     # enable, remove
```

## Vlastní server

Stačí Docker a zhruba 4 GB RAM a 10 GB disku. První spuštění stáhne a naimportuje Česko samo.

```sh
git clone https://github.com/schmic75-gasos/greenapi && cd greenapi
mkdir -p stack/app stack/data
CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o stack/app/greenapi .
cp deploy/run.sh stack/app/ && chmod +x stack/app/run.sh && cp deploy/compose.yml stack/
cd stack && docker compose up -d
```

Nová verze se nasadí bez výpadku: `sh deploy/update.sh "ssh muj-server"`. Spustí se vedle staré, převezme provoz až připravená a při chybě zůstane běžet stará. `tools/handover.sh` to zkouší pod zátěží.

Jízdní řády a výšky si server stáhne sám, vypne je `GTFS=0` a `DEM=0`. **Řády ze spojenka.cz jsou jen k nekomerčnímu použití**, jiný zdroj nastaví `GTFS_URL`.

Jiná oblast se naimportuje ručně, zdroj musí mít minutové změny:

```sh
./greenapi import oblast.osm.pbf data ČÍSLO_DÁVKY ČAS https://…/minute
./greenapi serve data
```

Nastavení přes proměnné: `ADDR` (`:8080`), `RATE_PER_MIN` (limit na IP, `0` vypne), `COMPACT_AT` (kdy slučovat změny), `FOLLOW` (`0` vypne aktualizace), `PUBLIC_URL` (adresa v RSS a OpenAPI).

Dokumentace i OpenAPI vznikají z jediného souboru `web/api.json`. Test hlídá, že popisuje všechny adresy serveru.

## Vývoj

```sh
go test ./...                                  # rychlé testy
GREEN_DATA=data go test -run Routes -v .       # trasy nad skutečnými daty
node tools/compare.mjs http://127.0.0.1:8080   # srovnání s Overpassem
node tools/pages.mjs http://127.0.0.1:8080     # stránky v simulovaném prohlížeči (npm i --no-save jsdom)
node tools/bench.mjs http://127.0.0.1:8080     # rychlost
```

## Licence

Kód je pod [MIT](LICENSE). Jízdní řády: CIS JŘ přes [spojenka.cz](https://www.spojenka.cz/jrdata), nekomerční použití. Výšky: [Terrain Tiles](https://registry.opendata.aws/terrain-tiles/) (SRTM, EU-DEM). Data jsou © přispěvatelé [OpenStreetMap](https://www.openstreetmap.org/copyright) pod ODbL, výřez a minutové změny připravuje [OpenStreetMap France](https://download.openstreetmap.fr). Webová mapa používá [Leaflet](https://leafletjs.com) (BSD-2-Clause).
