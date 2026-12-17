// Cloudflare Worker：转发代理（PicaCG 漫画 + 拷贝漫画共用同一个 Worker）。
// 作用：给请求补上服务器要求的请求头（浏览器里无法设置），并加上 CORS 头。
//  · 默认路径            -> 哔咔 API（picaapi.picacomic.com）
//  · /_copy/a/...        -> 拷贝漫画 JSON 接口（api.copy*.com），自动补 version/platform/region 等头
//  · /_copy/w/...        -> 拷贝漫画网站页面与章节接口（www.copy*.com），多个域名依次尝试
//  · /_copy/ping         -> 用来检查 Worker 是否已升级到支持拷贝漫画的版本
// 部署：Cloudflare Dashboard -> Workers & Pages -> Create -> 粘贴本文件 -> Deploy，
// 然后把得到的 https://xxx.workers.dev 填到 App「我的 → 设置 → 代理地址」。
const TARGET = 'https://picaapi.picacomic.com';
const COPY_API = ['api.copy4000.com', 'api.copy5000.com', 'api.copy3000.com', 'api.copy2000.online'];
const COPY_WEB = ['www.copy5000.com', 'www.copy4000.com', 'www.copy3000.com', 'www.2026copy.com'];
const SAFARI = 'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/26.0.1 Safari/605.1.15';

async function copyProxy(req, url, cors) {
  const base = { ...cors, 'access-control-expose-headers': 'x-copy-proxy', 'x-copy-proxy': '1' };
  const m = url.pathname.match(/^\/_copy\/(ping|a|w)(\/.*)?$/);
  const json = (o, status = 200) => new Response(JSON.stringify(o), { status, headers: { ...base, 'content-type': 'application/json' } });
  if (!m) return json({ code: 404, message: 'bad route' }, 404);
  if (m[1] === 'ping') return json({ code: 200, ok: 1 });
  const isApi = m[1] === 'a', hosts = isApi ? COPY_API : COPY_WEB, path = (m[2] || '/') + url.search;
  let last = '';
  for (const host of hosts) {
    const h = new Headers();
    if (isApi) {
      h.set('user-agent', 'COPY/3.0.0'); h.set('accept', 'application/json');
      h.set('version', '3.0.0'); h.set('platform', '3'); h.set('region', '1'); h.set('webp', '1');
    } else {
      h.set('user-agent', SAFARI); h.set('accept', req.headers.get('accept') || '*/*'); h.set('referer', `https://${host}/`);
      for (const k of ['dnts', 'x-requested-with']) { const v = req.headers.get(k); if (v) h.set(k, v); }
    }
    try {
      const r = await fetch(`https://${host}${path}`, { headers: h });
      if (r.status >= 500) { last = host + ' ' + r.status; continue; }
      return new Response(r.body, { status: r.status, headers: { ...base, 'content-type': r.headers.get('content-type') || 'text/plain' } });
    } catch (e) { last = host + ' ' + e.message; }
  }
  return json({ code: 502, message: '拷贝漫画所有线路都连不上：' + last }, 502);
}

export default {
  async fetch(req) {
    const url = new URL(req.url);
    const cors = {
      'access-control-allow-origin': req.headers.get('Origin') || '*',
      'access-control-allow-headers': req.headers.get('Access-Control-Request-Headers') || '*',
      'access-control-allow-methods': 'GET,POST,PUT,DELETE,PATCH,OPTIONS',
      'access-control-max-age': '86400',
      'vary': 'Origin',
    };
    if (req.method === 'OPTIONS') return new Response(null, { status: 204, headers: cors });
    if (url.pathname.startsWith('/_copy/')) return copyProxy(req, url, cors);

    const h = new Headers(req.headers);
    h.set('user-agent', 'okhttp/3.8.1');
    h.delete('origin');
    h.delete('referer');
    const hasBody = req.method !== 'GET' && req.method !== 'HEAD';
    try {
      const r = await fetch(TARGET + url.pathname + url.search, { method: req.method, headers: h, body: hasBody ? req.body : undefined });
      const out = new Headers(r.headers);
      for (const [k, v] of Object.entries(cors)) out.set(k, v);
      return new Response(r.body, { status: r.status, headers: out });
    } catch (e) {
      return new Response(JSON.stringify({ code: 502, message: 'proxy error: ' + e.message }), { status: 502, headers: { ...cors, 'content-type': 'application/json' } });
    }
  },
};
