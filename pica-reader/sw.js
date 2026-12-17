const CACHE = 'pica-reader-v12';
const FILES = ['./', './index.html', './manifest.webmanifest', './icon.svg', './icon-180.png', './icon-192.png', './icon-512.png'];
self.addEventListener('install', e => { e.waitUntil(caches.open(CACHE).then(c => c.addAll(FILES)).then(() => self.skipWaiting())); });
self.addEventListener('activate', e => {
  e.waitUntil(caches.keys().then(ks => Promise.all(ks.filter(k => k !== CACHE).map(k => caches.delete(k)))).then(() => self.clients.claim()));
});
// 应用自身文件：联网优先（总能拿到最新版，用 no-cache 重新校验，避免 GitHub Pages 的 10 分钟 HTTP 缓存），
// 联网超过 3.5 秒或断网时才用缓存兜底，所以仍可离线打开。
// API 与图片（跨域）不经过 Service Worker：数据缓存在 IndexedDB，图片走浏览器 HTTP 缓存。
self.addEventListener('fetch', e => {
  const u = new URL(e.request.url);
  if (e.request.method !== 'GET' || u.origin !== location.origin) return;
  e.respondWith((async () => {
    const cache = await caches.open(CACHE);
    try {
      const r = await Promise.race([fetch(e.request, { cache: 'no-cache' }), new Promise((_, rej) => setTimeout(() => rej(new Error('timeout')), 3500))]);
      if (r.ok) cache.put(e.request, r.clone());
      return r;
    } catch {
      const hit = await cache.match(e.request, { ignoreSearch: true });
      return hit || fetch(e.request);
    }
  })());
});
