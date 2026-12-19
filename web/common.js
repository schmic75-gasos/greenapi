// Společné pomůcky všech stránek. Data z API se vkládají vždy jako text, nikdy jako HTML.
'use strict';
const $ = id => document.getElementById(id);
const el = (tag, props = {}, ...kids) => { const e = document.createElement(tag); for (const [k, v] of Object.entries(props)) { if (v == null) continue; if (k.startsWith('on')) e[k] = v; else if (k === 'class') e.className = v; else if (k === 'style') e.style.cssText = v; else e.setAttribute(k, v); } e.append(...kids.filter(x => x != null)); return e; };
const fmt = (n, d = 0) => Number(n).toLocaleString('cs', { maximumFractionDigits: d });
const smartNum = n => fmt(n, Math.abs(n) >= 100 ? 0 : Math.abs(n) >= 10 ? 1 : 2);
const unitOf = u => ({ km: ' km', km2: ' km²' }[u] || '');
async function api(path, params = {}) {
  const q = new URLSearchParams(Object.entries(params).filter(([, v]) => v !== '' && v != null)), t = performance.now();
  const r = await fetch(path + (q.size ? '?' + q : '')); let j;
  try { j = await r.json(); } catch { throw Error('Server neodpověděl správně.'); }
  if (!r.ok) throw Error(j.error || 'Server neodpověděl správně.');
  if (j && typeof j === 'object') Object.defineProperty(j, 'ms', { value: Math.round(performance.now() - t) });
  return j;
}
const save = (name, text, type = 'text/csv;charset=utf-8') => { const a = el('a', { href: URL.createObjectURL(new Blob([text], { type })), download: name }); a.click(); setTimeout(() => URL.revokeObjectURL(a.href), 5000); };
const csv = rows => '\ufeff' + rows.map(r => r.map(v => /[";\n]/.test(v = String(v ?? '')) ? '"' + v.replaceAll('"', '""') + '"' : v).join(';')).join('\n');
const store = { get(k, d) { try { return JSON.parse(localStorage.getItem('green-' + k)) ?? d; } catch { return d; } }, set(k, v) { try { localStorage.setItem('green-' + k, JSON.stringify(v)); } catch { /* soukromý režim */ } } };

/* Záhlaví a motiv */
{
  const t = store.get('theme', ''); if (t) document.documentElement.dataset.theme = t;
  const nav = el('header', { class: 'top' }, el('b', {}, el('a', { href: '/' }, 'GreenAPI')));
  for (const [h, n] of [['/', 'Mapa'], ['/analyzy', 'Analýzy'], ['/tagy', 'Tagy'], ['/docs', 'API']]) nav.append(el('a', { class: 'l', href: h, 'aria-current': location.pathname === h ? 'page' : null }, n));
  const dark = () => document.documentElement.dataset.theme ? document.documentElement.dataset.theme === 'dark' : matchMedia('(prefers-color-scheme:dark)').matches;
  const b = el('button', { type: 'button' }); const label = () => { b.textContent = dark() ? 'Světlý režim' : 'Tmavý režim'; }; label();
  b.onclick = () => { const n = dark() ? 'light' : 'dark'; document.documentElement.dataset.theme = n; store.set('theme', n); label(); dispatchEvent(new Event('themechange')); };
  nav.append(b); document.body.prepend(nav);
}
/* Bublina s hodnotou u grafů, funguje myší i klávesnicí */
const tip = el('div', { id: 'tip', hidden: '' }); document.body.append(tip);
function hint(e, text) {
  const at = (x, y) => { tip.textContent = text; tip.hidden = false; const w = tip.offsetWidth, h = tip.offsetHeight; tip.style.left = Math.max(6, Math.min(x + 14, innerWidth - w - 6)) + 'px'; tip.style.top = Math.max(6, y - h - 12) + 'px'; };
  e.addEventListener('pointermove', v => at(v.clientX, v.clientY)); e.addEventListener('pointerleave', () => { tip.hidden = true; });
  e.addEventListener('focus', () => { const r = e.getBoundingClientRect(); at(r.left + r.width / 2, r.top); }); e.addEventListener('blur', () => { tip.hidden = true; }); return e;
}

/* Vodorovné sloupce. rows: [{name, a, b, sub, none, go}], hodnoty a/b jsou délky, va/vb popisky */
function bars(rows, { series } = {}) {
  const max = Math.max(...rows.flatMap(r => [r.a || 0, r.b || 0]), 1e-9), out = el('div');
  if (series) out.append(el('div', { class: 'legend' }, ...series.map((s, i) => el('span', {}, el('i', { style: `background:var(--s${i + 1})` }), s))));
  for (const r of rows) {
    const t = el('span', { class: 't' }, el('i', { class: r.none ? 'none' : '', style: `width:${100 * (r.a || 0) / max}%` }));
    if (series) t.append(el('i', { class: 'b', style: `width:${100 * (r.b || 0) / max}%` }));
    const v = el('span', { class: 'v' }, r.va); if (r.sub) v.append(el('small', {}, r.sub));
    out.append(hint(el(r.go ? 'button' : 'div', { class: 'bar', type: r.go ? 'button' : null, onclick: r.go }, el('span', {}, r.name), t, v), r.tip || `${r.name}: ${r.va}`));
  }
  return out;
}
function columns(list, unit = '') { // [{name, value}]
  const max = Math.max(...list.map(x => x.value), 1), c = el('div', { class: 'cols' });
  for (const x of list) c.append(hint(el('div', { tabindex: '0' }, el('i', { style: `height:${100 * x.value / max}%` })), `${x.name}: ${fmt(x.value, 1)}${unit}`));
  return el('div', {}, c, el('div', { class: 'axis' }, el('span', {}, list[0]?.name ?? ''), el('span', {}, list.at(-1)?.name ?? '')));
}
function lineChart(list, unit = '') { // [{day, value}]
  if (list.length < 2) return el('p', { class: 'hint' }, list.length ? `Vývoj se začal sbírat ${new Date(list[0].day).toLocaleDateString('cs')}, graf se ukáže zítra.` : 'Vývoj zatím není k dispozici.');
  const W = 640, H = 200, vs = list.map(x => x.value); let lo = Math.min(...vs), hi = Math.max(...vs); if (lo === hi) { lo -= 1; hi += 1; }
  const x = i => 8 + i * (W - 16) / (list.length - 1), y = v => 22 + (H - 50) * (1 - (v - lo) / (hi - lo)), S = (n, a, ...k) => { const e = document.createElementNS('http://www.w3.org/2000/svg', n); for (const [p, v] of Object.entries(a)) e.setAttribute(p, v); e.append(...k); return e; };
  const g = S('svg', { viewBox: `0 0 ${W} ${H}`, role: 'img', 'aria-label': `Vývoj od ${list[0].day} do ${list.at(-1).day}`, style: 'width:100%;display:block' });
  for (const v of [lo, hi]) g.append(S('line', { x1: 8, x2: W - 8, y1: y(v), y2: y(v), stroke: 'var(--line)' }), S('text', { x: 8, y: y(v) - 5 }, smartNum(v) + unit));
  g.append(S('path', { d: list.map((p, i) => (i ? 'L' : 'M') + x(i) + ' ' + y(p.value)).join(''), fill: 'none', stroke: 'var(--s1)', 'stroke-width': 2, 'stroke-linejoin': 'round' }));
  list.forEach((p, i) => g.append(hint(S('rect', { x: x(i) - (W / list.length) / 2, y: 0, width: W / list.length, height: H, fill: 'transparent' }), `${new Date(p.day).toLocaleDateString('cs')}: ${smartNum(p.value)}${unit}`)));
  g.append(S('circle', { cx: x(list.length - 1), cy: y(vs.at(-1)), r: 5, fill: 'var(--s1)', stroke: 'var(--bg)', 'stroke-width': 2 }), S('text', { x: 8, y: H - 4 }, new Date(list[0].day).toLocaleDateString('cs')), S('text', { x: W - 8, y: H - 4, 'text-anchor': 'end' }, new Date(list.at(-1).day).toLocaleDateString('cs')));
  return g;
}
const ago = iso => { const m = Math.max(0, Math.round((Date.now() - Date.parse(iso)) / 60000)); return m < 1 ? 'před chvílí' : m < 90 ? `před ${m} min` : `před ${Math.round(m / 60)} h`; };
function tiles(map) { return L.tileLayer('https://tile.openstreetmap.org/{z}/{x}/{y}.png', { maxZoom: 19, className: 'tiles', attribution: '© přispěvatelé <a href="https://www.openstreetmap.org/copyright">OpenStreetMap</a>' }).addTo(map); }

/* České názvy hodnot */
const CZ = {
  '?': 'neuvedeno', '*': 'ostatní', asphalt: 'asfalt', paving_stones: 'dlažba', sett: 'kostky', cobblestone: 'kočičí hlavy', unhewn_cobblestone: 'hrubé kameny', concrete: 'beton', 'concrete:plates': 'betonové panely', 'concrete:lanes': 'betonové pásy', paved: 'zpevněný, neurčeno', unpaved: 'nezpevněný, neurčeno', gravel: 'hrubý štěrk', fine_gravel: 'jemný štěrk', compacted: 'zhutněný', ground: 'hlína', dirt: 'prach a hlína', earth: 'zemina', grass: 'tráva', grass_paver: 'zatravňovací dlažba', sand: 'písek', pebblestone: 'oblázky', wood: 'dřevo', metal: 'kov', mud: 'bláto', rock: 'skála', woodchips: 'štěpka', tartan: 'tartan', chipseal: 'nátěr',
  motorway: 'dálnice', motorway_link: 'dálniční nájezdy', trunk: 'silnice pro motorová vozidla', trunk_link: 'nájezdy (trunk)', primary: 'I. třída', primary_link: 'nájezdy (I. třída)', secondary: 'II. třída', secondary_link: 'nájezdy (II. třída)', tertiary: 'III. třída', tertiary_link: 'nájezdy (III. třída)', unclassified: 'místní mimo obec', residential: 'ulice', living_street: 'obytná zóna', service: 'účelové', track: 'polní a lesní', path: 'pěšina', footway: 'chodník', cycleway: 'cyklostezka', steps: 'schody', pedestrian: 'pěší zóna', bridleway: 'jezdecká stezka', road: 'neurčeno',
  yes: 'ano', no: 'ne', both: 'oboustranný', left: 'vlevo', right: 'vpravo', separate: 'zakreslený zvlášť', none: 'žádný', excellent: 'výborný', good: 'dobrý', intermediate: 'ucházející', bad: 'špatný', very_bad: 'velmi špatný', horrible: 'hrozný', very_horrible: 'příšerný', impassable: 'nesjízdný', grade1: '1 – pevná', grade2: '2 – převážně pevná', grade3: '3 – smíšená', grade4: '4 – převážně měkká', grade5: '5 – měkká',
  designated: 'stezky vyhrazené i kolům', lane: 'pruhy na vozovce', shared_lane: 'piktokoridory', share_busway: 'spolu s autobusy', rail: 'železnice', tram: 'tramvaj', subway: 'metro', narrow_gauge: 'úzkokolejka', abandoned: 'zaniklé', disused: 'nepoužívané', razed: 'odstraněné', construction: 've stavbě', platform: 'nástupiště', funicular: 'lanovka na kolejích', miniature: 'miniaturní', preserved: 'muzejní', light_rail: 'lehká železnice', river: 'řeky', stream: 'potoky', canal: 'kanály', ditch: 'příkopy', drain: 'odvodnění', line: 'vysoké a velmi vysoké napětí', minor_line: 'nízké a střední napětí', cable: 'kabely v zemi',
  forest: 'les', farmland: 'pole', meadow: 'louka', industrial: 'průmysl', commercial: 'kanceláře a služby', retail: 'obchody', orchard: 'sad', vineyard: 'vinice', farmyard: 'statky', quarry: 'lom', cemetery: 'hřbitov', allotments: 'zahrádky', railway: 'dráha', military: 'armáda', brownfield: 'opuštěná plocha', greenfield: 'plocha k zástavbě', landfill: 'skládka', recreation_ground: 'rekreace', plant_nursery: 'školka rostlin', garages: 'garáže', basin: 'nádrž', religious: 'církevní', education: 'školství', water: 'voda', scrub: 'křoviny', grassland: 'travnatá plocha', wetland: 'mokřad', heath: 'vřesoviště', bare_rock: 'skála', scree: 'suť', beach: 'pláž',
  house: 'rodinný dům', detached: 'samostatný dům', apartments: 'bytový dům', garage: 'garáž', shed: 'kůlna', roof: 'přístřešek', farm: 'statek', farm_auxiliary: 'hospodářská', cabin: 'chata', school: 'škola', church: 'kostel', chapel: 'kaple', warehouse: 'sklad', hut: 'bouda', greenhouse: 'skleník', office: 'kancelářská', hospital: 'nemocnice', semidetached_house: 'dvojdomek', terrace: 'řadové domy', public: 'veřejná', civic: 'občanská', barn: 'stodola', bungalow: 'bungalov', ruins: 'zřícenina', transformer_tower: 'trafostanice', static_caravan: 'mobilní dům',
};
const cz = v => CZ[v] || v;
