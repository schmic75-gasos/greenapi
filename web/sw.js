// Offline základ aplikace. Stránky se berou vždy nejdřív ze sítě, takže nová verze se projeví hned.
// Skripty mají adresu podle obsahu a smí se uložit. Odpovědi API ani mapové dlaždice se neukládají.
const CACHE = 'green-1', PAGES = ['/', '/analyzy', '/tagy', '/tyden', '/docs'];
self.addEventListener('install', e => { self.skipWaiting(); e.waitUntil((async () => { const c = await caches.open(CACHE); for (const p of PAGES) try { const r = await fetch(p, { cache: 'no-cache' }); if (!r.ok) continue; await c.put(p, r.clone()); for (const m of (await r.text()).matchAll(/"(\/assets\/[^"]+\?v=\w+)"/g)) if (!await c.match(m[1])) await c.add(m[1]); } catch { /* doplní se při další návštěvě */ } })()); });
self.addEventListener('activate', e => e.waitUntil((async () => { for (const k of await caches.keys()) if (k !== CACHE) await caches.delete(k); await self.clients.claim(); })()));
self.addEventListener('fetch', e => {
  const u = new URL(e.request.url); if (e.request.method !== 'GET' || u.origin !== location.origin) return;
  if (u.pathname.startsWith('/assets/') && u.searchParams.has('v')) e.respondWith((async () => { const c = await caches.open(CACHE), hit = await c.match(e.request); if (hit) return hit; const r = await fetch(e.request); if (r.ok) { for (const k of await c.keys()) if (new URL(k.url).pathname === u.pathname) await c.delete(k); await c.put(e.request, r.clone()); } return r; })());
  else if (e.request.mode === 'navigate' && PAGES.includes(u.pathname)) e.respondWith((async () => { const c = await caches.open(CACHE); try { const r = await fetch(e.request); if (r.ok) await c.put(u.pathname, r.clone()); return r; } catch { return await c.match(u.pathname) || new Response('Jsi offline a tahle stránka ještě není uložená.', { status: 503, headers: { 'Content-Type': 'text/plain; charset=utf-8' } }); } })());
});
