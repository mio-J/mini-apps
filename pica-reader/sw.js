const CACHE = 'pica-reader-v11';
const FILES = ['./', './index.html', './manifest.webmanifest', './icon.svg', './icon-180.png', './icon-192.png', './icon-512.png'];
self.addEventListener('install', e => { e.waitUntil(caches.open(CACHE).then(c => c.addAll(FILES)).then(() => self.skipWaiting())); });
self.addEventListener('activate', e => {
  e.waitUntil(caches.keys().then(ks => Promise.all(ks.filter(k => k !== CACHE).map(k => caches.delete(k)))).then(() => self.clients.claim()));
});
async function notify() {
  for (const c of await self.clients.matchAll()) c.postMessage({ type: 'app-updated' });
}
// 应用自身文件：缓存优先（秒开），同时后台更新；页面有新版本时通知前端提示刷新。
// API 与图片（跨域）不经过 Service Worker：数据缓存在 IndexedDB，图片走浏览器 HTTP 缓存。
self.addEventListener('fetch', e => {
  const u = new URL(e.request.url);
  if (e.request.method !== 'GET' || u.origin !== location.origin) return;
  e.respondWith((async () => {
    const cache = await caches.open(CACHE);
    const hit = await cache.match(e.request, { ignoreSearch: true });
    const update = fetch(e.request).then(async r => {
      if (r.ok) {
        if (hit && (e.request.mode === 'navigate' || u.pathname.endsWith('index.html'))) {
          const [a, b] = await Promise.all([hit.clone().text(), r.clone().text()]);
          if (a !== b) notify();
        }
        cache.put(e.request, r.clone());
      }
      return r;
    }).catch(() => hit);
    if (hit) { e.waitUntil(update); return hit; }
    return update;
  })());
});
