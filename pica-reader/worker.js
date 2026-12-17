// Cloudflare Worker：哔咔 API 转发代理。
// 作用：给请求补上服务器要求的 User-Agent（浏览器里无法设置），并加上 CORS 头。
// 部署：Cloudflare Dashboard -> Workers & Pages -> Create -> 粘贴本文件 -> Deploy，
// 然后把得到的 https://xxx.workers.dev 填到 App「我的 → 设置 → 代理地址」。
const TARGET = 'https://picaapi.picacomic.com';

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
