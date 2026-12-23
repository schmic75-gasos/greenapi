/*! GreenAPI pro JavaScript | MIT | https://green.zdvac.cz/docs#knihovna */
export class GreenError extends Error {
  constructor(status, message, retryAfter, info = {}) { super(message); this.name = 'GreenError'; this.status = status; this.retryAfter = retryAfter; this.code = info.code; this.param = info.param; this.hint = info.hint; }
}
const pts = p => Array.isArray(p) ? p.map(x => Array.isArray(x) ? x.join(',') : `${x.lat},${x.lon ?? x.lng}`).join(';') : p;
const box = b => Array.isArray(b) ? b.join(',') : b && typeof b.getSouth === 'function' ? [b.getSouth(), b.getWest(), b.getNorth(), b.getEast()].join(',') : b;

export class GreenAPI {
  /** base: adresa serveru, retries: kolikrát počkat při vytížení, timeout v ms, key: nepovinný API klíč s vyšším limitem */
  constructor({ base = 'https://green.zdvac.cz', retries = 2, timeout = 30000, fetch: f, key } = {}) { this.base = base.replace(/\/+$/, ''); this.retries = retries; this.timeout = timeout; this.key = key; this.fetch = f || ((...a) => globalThis.fetch(...a)); }

  /** Obecné volání libovolné adresy. options: { signal, text } */
  async call(path, params = {}, { signal, text = false } = {}) {
    const body = new URLSearchParams();
    for (const [k, v] of Object.entries(params)) if (v != null && v !== '' && v !== false) body.set(k, Array.isArray(v) ? v.join(',') : String(v));
    for (let i = 0; ; i++) {
      const stop = new AbortController(), timer = setTimeout(() => stop.abort(new GreenError(0, 'Server neodpověděl včas')), this.timeout), off = () => stop.abort(signal.reason);
      if (signal?.aborted) { clearTimeout(timer); throw signal.reason; }
      signal?.addEventListener('abort', off, { once: true });
      try {
        // Dlouhé dotazy se nevejdou do adresy, krátké se metodou GET lépe ukládají do mezipaměti
        const long = String(body).length > 1500, headers = { ...(this.key && { 'X-API-Key': this.key }), ...(long && { 'Content-Type': 'application/json' }) }, r = await this.fetch(this.base + path + (long || ![...body].length ? '' : '?' + body), { signal: stop.signal, headers, ...(long && { method: 'POST', body: JSON.stringify(Object.fromEntries(body)) }) });
        if (r.ok) return text ? await r.text() : await r.json();
        const wait = Number(r.headers.get('retry-after')) || 0;
        if ((r.status === 429 || r.status === 503) && i < this.retries) { await r.body?.cancel(); await new Promise(ok => setTimeout(ok, Math.min(wait || 1 + i * 2, 30) * 1000)); continue; }
        const e = await r.json().catch(() => ({})); throw new GreenError(r.status, e.error || `Chyba ${r.status}`, wait, e);
      } catch (e) { throw stop.signal.aborted && !(e instanceof GreenError) ? stop.signal.reason ?? e : e; } finally { clearTimeout(timer); signal?.removeEventListener('abort', off); }
    }
  }
  // Hledání
  ask(q, o = {}, x) { return this.call('/v1/ask', { q, ...o }, x); }
  search(q, o = {}, x) { return this.call('/v1/search', { q, ...o, bbox: box(o.bbox) }, x).then(r => r.results); }
  suggest(q, o = {}, x) { return this.call('/v1/suggest', { q, ...o }, x).then(r => r.results); }
  reverse(lat, lon, x) { return this.call('/v1/reverse', { lat, lon }, x); }
  near(lat, lon, tags, o = {}, x) { return this.call('/v1/near', { lat, lon, tags, ...o }, x).then(r => r.results); }
  // Trasy
  route(points, o = {}, x) { return this.call('/v1/route', { points: pts(points), ...o }, x); }
  matrix(from, to, o = {}, x) { return this.call('/v1/matrix', { from: pts(from), to: to && pts(to), ...o }, x).then(r => r.durations_s); }
  reach(lat, lon, minutes, o = {}, x) { return this.call('/v1/reach', { lat, lon, minutes, ...o }, x); }
  along(from, to, tags, o = {}, x) { return this.call('/v1/along', { points: pts([from, to]), tags, ...o }, x); }
  elevation(points, o = {}, x) { return this.call('/v1/elevation', { points: pts(points), ...o }, x); }
  transit(from, to, o = {}, x) { return this.call('/v1/transit', { from: pts([from]), to: pts([to]), ...o }, x); }
  departures(o = {}, x) { return this.call('/v1/departures', o, x); }
  // Dotazy a změny
  /** Overpass QL. Při [out:xml] nebo csv předej { text: true }. */
  query(data, x) { return this.call('/v1/query', { data }, x); }
  object(type, id, o = {}, x) { return this.call(`/v1/object/${type}/${id}`, o, x); }
  history(type, id, o = {}, x) { return this.call(`/v1/history/${type}/${id}`, o, x); }
  changes(o = {}, x) { return this.call('/v1/changes', { ...o, bbox: box(o.bbox) }, x); }
  qa(o = {}, x) { return this.call('/v1/qa', { ...o, bbox: box(o.bbox) }, x); }
  /** Sleduje nové změny. Vrací funkci, která sledování ukončí. */
  watch(o, onChange, { interval = 30000, onError } = {}) {
    let last = o.from || null, live = true, timer;
    const tick = async () => { try { const r = await this.changes({ ...o, from: last || '1m', limit: 1000 }); if (live && last) r.changes.forEach(onChange); last = r.data_time; } catch (e) { onError?.(e); } if (live) timer = setTimeout(tick, interval); };
    tick(); return () => { live = false; clearTimeout(timer); };
  }
  // Statistiky
  stats(area, x) { return this.call('/v1/stats', { area }, x); }
  rank(metric, o = {}, x) { return this.call('/v1/stats/rank', { metric, ...o }, x).then(r => r.rows); }
  quality(area, x) { return this.call('/v1/quality', { area }, x); }
  weekly(o = {}, x) { return this.call('/v1/weekly', o, x); }
  tag(key, value, o = {}, x) { return this.call('/v1/tags/info', { key, value, ...o }, x); }
  status(x) { return this.call('/v1/status', {}, x); }
  /** Spotřeba API klíče po dnech */
  usage(o = {}, x) { return this.call('/v1/usage', o, x); }
  /** Trasa jako text GPX */
  gpx(points, o = {}, x) { return this.call('/v1/route', { points: pts(points), ...o, format: 'gpx' }, { ...x, text: true }); }

  /** Vloží do prvku živou mapu. what: { co: 'trasa', from, to } a další pole z tlačítka Odkaz */
  embed(target, what = {}, { height = 420 } = {}) {
    const f = document.createElement('iframe'), { view, ...p } = what;
    f.src = `${this.base}/embed?${new URLSearchParams(p)}${view ? '#' + view.join('/') : ''}`; f.title = 'Mapa GreenAPI'; f.loading = 'lazy'; f.allow = 'geolocation'; f.style.cssText = `width:100%;height:${typeof height === 'number' ? height + 'px' : height};border:0;border-radius:8px`;
    (typeof target === 'string' ? document.querySelector(target) : target).append(f); return f;
  }
}
export default GreenAPI;
