// Vložení mapy jedním řádkem: <script src="https://green.zdvac.cz/embed.js" data-co="trasa" data-from="Plzeň" data-to="Klatovy"></script>
(() => {
  const s = document.currentScript, { height = '420', view = '', ...p } = s.dataset, f = document.createElement('iframe');
  f.src = `${new URL(s.src).origin}/embed?${new URLSearchParams(p)}${view ? '#' + view : ''}`; f.title = s.title || 'Mapa GreenAPI'; f.loading = 'lazy'; f.allow = 'geolocation';
  f.style.cssText = `width:100%;height:${/^\d+$/.test(height) ? height + 'px' : height};border:0;border-radius:8px`; s.after(f);
})();
