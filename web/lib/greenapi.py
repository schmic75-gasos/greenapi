"""GreenAPI pro Python | MIT | https://green.zdvac.cz/docs#python

Jeden soubor bez závislostí (jen standardní knihovna), Python 3.8 a novější.

    from greenapi import GreenAPI
    g = GreenAPI()                      # nebo GreenAPI(key="g_…") pro vyšší limit
    for p in g.search("Koterovská 43 Plzeň"):
        print(p["label"], p["lat"], p["lon"])
    r = g.route([(49.7475, 13.3776), (49.4405, 12.9305)], profile="bike")
    print(r["distance_m"], r["duration_s"])

Když je server vytížený (429, 503), knihovna sama počká podle Retry-After a zkusí to znovu.
Chyby vyhazuje jako GreenError s atributy status, code, param a hint.
"""

import json
import time
import urllib.error
import urllib.parse
import urllib.request

__all__ = ["GreenAPI", "GreenError"]
__version__ = "1.0"


class GreenError(Exception):
    def __init__(self, status, message, retry_after=0, info=None):
        super().__init__(message)
        info = info or {}
        self.status = status
        self.retry_after = retry_after
        self.code = info.get("code")
        self.param = info.get("param")
        self.hint = info.get("hint")
        self.message_en = info.get("message_en")


def _pts(points):
    """[(lat, lon), …], [{"lat":…, "lon":…}, …] nebo hotový text "lat,lon;lat,lon"."""
    if isinstance(points, str):
        return points
    out = []
    for p in points:
        if isinstance(p, dict):
            out.append("%s,%s" % (p["lat"], p.get("lon", p.get("lng"))))
        else:
            out.append("%s,%s" % (p[0], p[1]))
    return ";".join(out)


def _box(b):
    return ",".join(str(x) for x in b) if isinstance(b, (list, tuple)) else b


class GreenAPI:
    def __init__(self, base="https://green.zdvac.cz", key=None, retries=2, timeout=30):
        self.base = base.rstrip("/")
        self.key = key
        self.retries = retries
        self.timeout = timeout

    def call(self, path, params=None, text=False):
        """Obecné volání libovolné adresy. text=True vrátí tělo jako řetězec (GPX, CSV, XML)."""
        q = {}
        for k, v in (params or {}).items():
            if v is None or v is False or v == "":
                continue
            if v is True:
                v = "true"
            elif isinstance(v, (list, tuple)):
                v = ",".join(str(x) for x in v)
            q[k] = str(v)
        body = urllib.parse.urlencode(q)
        headers = {"Accept-Encoding": "identity", "User-Agent": "greenapi-python/" + __version__}
        if self.key:
            headers["X-API-Key"] = self.key
        for attempt in range(self.retries + 1):
            # dlouhé dotazy se nevejdou do adresy, krátké se metodou GET lépe ukládají do mezipaměti
            if len(body) > 1500:
                headers["Content-Type"] = "application/json"
                req = urllib.request.Request(self.base + path, data=json.dumps(q).encode(), headers=headers, method="POST")
            else:
                req = urllib.request.Request(self.base + path + ("?" + body if body else ""), headers=headers)
            try:
                with urllib.request.urlopen(req, timeout=self.timeout) as r:
                    data = r.read().decode("utf-8")
                    return data if text else json.loads(data)
            except urllib.error.HTTPError as e:
                wait = int(e.headers.get("Retry-After") or 0)
                if e.code in (429, 503) and attempt < self.retries:
                    time.sleep(min(wait or 1 + attempt * 2, 30))
                    continue
                try:
                    info = json.loads(e.read().decode("utf-8"))
                except Exception:
                    info = {}
                raise GreenError(e.code, info.get("error") or "Chyba %d" % e.code, wait, info) from None
            except urllib.error.URLError as e:
                raise GreenError(0, "Server není dostupný: %s" % e.reason) from None

    # Hledání
    def ask(self, q, **o):
        return self.call("/v1/ask", dict(q=q, **o))

    def search(self, q, bbox=None, **o):
        return self.call("/v1/search", dict(q=q, bbox=_box(bbox), **o))["results"]

    def suggest(self, q, **o):
        return self.call("/v1/suggest", dict(q=q, **o))["results"]

    def reverse(self, lat, lon):
        return self.call("/v1/reverse", {"lat": lat, "lon": lon})

    def near(self, lat, lon, tags, **o):
        return self.call("/v1/near", dict(lat=lat, lon=lon, tags=tags, **o))["results"]

    # Trasy
    def route(self, points, **o):
        return self.call("/v1/route", dict(points=_pts(points), **o))

    def gpx(self, points, **o):
        """Trasa jako text GPX, s výškami, když je server má."""
        return self.call("/v1/route", dict(points=_pts(points), format="gpx", **o), text=True)

    def matrix(self, sources, targets=None, **o):
        return self.call("/v1/matrix", dict(**{"from": _pts(sources), "to": targets and _pts(targets)}, **o))["durations_s"]

    def reach(self, lat, lon, minutes, **o):
        return self.call("/v1/reach", dict(lat=lat, lon=lon, minutes=minutes, **o))

    def along(self, start, end, tags, **o):
        return self.call("/v1/along", dict(points=_pts([start, end]), tags=tags, **o))

    def elevation(self, points, **o):
        return self.call("/v1/elevation", dict(points=_pts(points), **o))

    def transit(self, start, end, **o):
        return self.call("/v1/transit", dict(**{"from": _pts([start]), "to": _pts([end])}, **o))

    def departures(self, **o):
        return self.call("/v1/departures", o)

    # Dotazy a změny
    def query(self, data, text=False):
        """Overpass QL. Při [out:xml] nebo [out:csv] předej text=True."""
        return self.call("/v1/query", {"data": data}, text=text)

    def object(self, type, id, **o):
        return self.call("/v1/object/%s/%d" % (type, id), o)

    def history(self, type, id, **o):
        return self.call("/v1/history/%s/%d" % (type, id), o)

    def changes(self, bbox=None, **o):
        return self.call("/v1/changes", dict(bbox=_box(bbox), **o))

    def qa(self, bbox=None, **o):
        return self.call("/v1/qa", dict(bbox=_box(bbox), **o))

    # Statistiky
    def stats(self, area=None):
        return self.call("/v1/stats", {"area": area})

    def rank(self, metric, **o):
        return self.call("/v1/stats/rank", dict(metric=metric, **o))["rows"]

    def quality(self, area=None):
        return self.call("/v1/quality", {"area": area})

    def weekly(self, **o):
        return self.call("/v1/weekly", o)

    def tag(self, key, value=None, **o):
        return self.call("/v1/tags/info", dict(key=key, value=value, **o))

    def status(self):
        return self.call("/v1/status")

    def usage(self, days=30):
        """Spotřeba API klíče po dnech."""
        return self.call("/v1/usage", {"days": days})
