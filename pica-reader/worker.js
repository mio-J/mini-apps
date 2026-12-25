// Cloudflare Worker：转发代理（PicaCG 漫画 + 拷贝漫画共用同一个 Worker）。
// 作用：给请求补上服务器要求的请求头（浏览器里无法设置），并加上 CORS 头。
//  · 默认路径            -> 哔咔 API（picaapi.picacomic.com）
//  · /_copy/a/...        -> 拷贝漫画 App 接口（api.2024manga.com 等），自动补 App 请求头，多个线路依次尝试
//  · /_copy/ping         -> 用来检查 Worker 是否已升级到支持拷贝漫画的版本
//  · /_p?url=...         -> 通用代理：抓取任意网页（可指定编码/UA/Referer），加 CORS；新增站点只需改前端，详见下方说明
// 部署：Cloudflare Dashboard -> Workers & Pages -> Create -> 粘贴本文件 -> Deploy，
// 然后把得到的 https://xxx.workers.dev 填到 App「我的 → 设置 → 代理地址」。
const TARGET = 'https://picaapi.picacomic.com';
const COPY_API = ['api.2024manga.com', 'mapi.elfgjfghkk.club', 'mapi.fgjfghkkcenter.club', 'mapi.fgjfghkk.club'];
const COPY_UA = 'Mozilla/5.0 (Linux; Android 13; Pixel 7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/141.0.0.0 Mobile Safari/537.36 Edg/141.0.0.0';

async function copyProxy(req, url, cors) {
  const base = { ...cors, 'access-control-expose-headers': 'x-copy-proxy', 'x-copy-proxy': '2' };
  const m = url.pathname.match(/^\/_copy\/(ping|a)(\/.*)?$/);
  const json = (o, status = 200) => new Response(JSON.stringify(o), { status, headers: { ...base, 'content-type': 'application/json' } });
  if (!m) return json({ code: 404, message: 'bad route' }, 404);
  if (m[1] === 'ping') return json({ code: 200, ok: 2 });
  const path = (m[2] || '/') + url.search;
  const h = new Headers({
    'user-agent': COPY_UA, 'x-requested-with': 'com.manga2020.app', 'authorization': 'Token',
    'platform': '3', 'version': '2024.4.28', 'webp': '1', 'accept': 'application/json',
  });
  let last = '';
  for (const host of COPY_API) {
    try {
      const r = await fetch(`https://${host}${path}`, { headers: h });
      if (r.status >= 500) { last = host + ' ' + r.status; continue; }
      return new Response(r.body, { status: r.status, headers: { ...base, 'content-type': r.headers.get('content-type') || 'application/json' } });
    } catch (e) { last = host + ' ' + e.message; }
  }
  return json({ code: 502, message: '拷贝漫画所有线路都连不上：' + last }, 502);
}

// ---------- 通用代理 /_p（以后新增站点只改前端，不用再改这里）----------
// 用法：GET /_p?url=<目标网址>[&cs=gbk][&enc=gbk][&ua=mobile|pc|<自定义UA>][&ref=<Referer>][&h=<JSON 额外请求头>][&m=POST]（POST 时请求体原样转发）
//   cs  : 响应的字符编码（如 gbk / big5 / shift_jis），Worker 解码成 UTF-8 再返回；不写则按响应头，非文本原样透传（图片等）
//   ttl : （可选，秒，最大 3600）仅对 GET 的 JSON 响应有效：在 Worker 内存里缓存这么久，减少打到目标站点的请求；
//         目标站点返回 429（限流）时先等 1.5 秒重试一次，仍被限流就返回之前缓存的旧结果（响应头 x-p-cache: STALE）
//   enc : 目标网址里的查询参数要用什么编码重新编码（如 gbk；很多老站的搜索框要求 GBK）
// 响应头：x-final-url（跳转后的最终地址）、x-p-ver（Worker 版本，前端用来判断是否已升级）
// 安全：只接受来自本项目页面（github.io / localhost）的浏览器请求，且不允许访问内网/本机地址。
const P_VER = '2';
const P_ORIGINS = [/^https:\/\/mio-j\.github\.io$/, /^http:\/\/localhost(:\d+)?$/, /^http:\/\/127\.0\.0\.1(:\d+)?$/];
const P_BLOCK = /^(localhost(:|$)|[^:]*\.(local|internal|localhost)(:|$)|127\.|10\.|0\.|192\.168\.|169\.254\.|172\.(1[6-9]|2\d|3[01])\.|\[)/i;
const P_UA = {
  mobile: 'Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.0 Mobile/15E148 Safari/604.1',
  pc: 'Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/141.0.0.0 Safari/537.36',
};
// 浏览器/Worker 都没有 GBK 编码器，用解码器反推一张 GBK 双字节表（只对要搜索的字符现算，结果缓存）
let GBK_MAP = null;
function gbkEncode(str) {
  if (!GBK_MAP) {
    GBK_MAP = new Map(); const d = new TextDecoder('gbk');
    for (let a = 0x81; a <= 0xFE; a++) for (let b = 0x40; b <= 0xFE; b++) { if (b === 0x7F) continue; const ch = d.decode(new Uint8Array([a, b])); if (ch.length === 1 && ch !== '\uFFFD') GBK_MAP.set(ch, [a, b]); }
  }
  let out = '';
  for (const ch of str) {
    const c = ch.codePointAt(0);
    if (c < 0x80) out += /[A-Za-z0-9._~-]/.test(ch) ? ch : '%' + c.toString(16).toUpperCase().padStart(2, '0');
    else { const m = GBK_MAP.get(ch); if (m) out += m.map(x => '%' + x.toString(16).toUpperCase()).join(''); }
  }
  return out;
}

// 内存缓存（只在同一个 Worker 实例存活期间有效，实例被回收就没了；只是尽量减少请求，不保证命中）
const PCACHE = new Map();
const PCACHE_KEEP = 6 * 3600e3, PCACHE_MAX = 200;
const sleepMs = ms => new Promise(r => setTimeout(r, ms));

async function genericProxy(req, url, cors) {
  const out = { ...cors, 'access-control-expose-headers': 'x-final-url,x-p-ver,x-p-cache', 'x-p-ver': P_VER };
  const fail = (status, message) => new Response(JSON.stringify({ error: message }), { status, headers: { ...out, 'content-type': 'application/json; charset=utf-8' } });
  if (url.pathname === '/_p/ping') return new Response('{"ok":1}', { headers: { ...out, 'content-type': 'application/json' } });
  const origin = req.headers.get('Origin') || '';
  if (!P_ORIGINS.some(r => r.test(origin))) return fail(403, '只允许从本项目的页面使用这个代理');
  const q = url.searchParams;
  let target;
  try { target = new URL(q.get('url') || ''); } catch { return fail(400, '缺少或无效的 url 参数'); }
  if (!/^https?:$/.test(target.protocol) || P_BLOCK.test(target.host)) return fail(403, '不允许访问这个地址');
  if ((q.get('enc') || '').toLowerCase() === 'gbk') {
    const parts = [...target.searchParams.entries()].map(([k, v]) => `${gbkEncode(k)}=${gbkEncode(v)}`);
    target.search = ''; target.href = target.href.split('?')[0] + (parts.length ? '?' + parts.join('&') : '');
  }
  let extra = {}; try { extra = JSON.parse(q.get('h') || '{}'); } catch {}
  const ua = q.get('ua') || 'mobile';
  const h = new Headers({ 'user-agent': P_UA[ua] || ua, 'accept-language': 'zh-CN,zh;q=0.9,en;q=0.6', ...extra });
  if (q.get('ref')) h.set('referer', q.get('ref'));
  const method = (q.get('m') || req.method).toUpperCase();
  const hasBody = method !== 'GET' && method !== 'HEAD';
  if (hasBody && req.headers.get('content-type')) h.set('content-type', req.headers.get('content-type'));
  const ttl = method === 'GET' ? Math.min(3600, Math.max(0, +q.get('ttl') || 0)) * 1000 : 0;
  const ck = ttl ? `${ua}|${target.href}|${q.get('h') || ''}` : '';
  const reply = (e, tag) => new Response(e.buf.slice(0), { status: 200, headers: { ...out, 'x-final-url': e.url, 'content-type': e.ct, 'cache-control': 'no-store', 'x-p-cache': tag } });
  if (ck) { const e = PCACHE.get(ck); if (e && Date.now() - e.t < ttl) return reply(e, 'HIT'); }
  const go = () => fetch(target.href, { method, headers: h, body: hasBody ? req.body : undefined, redirect: 'follow' });
  let r;
  try {
    r = await go();
    if (ck && r.status === 429) { await sleepMs(1500); r = await go(); }
  } catch (e) {
    const old = ck && PCACHE.get(ck); if (old) return reply(old, 'STALE');
    return fail(502, '目标站点连不上：' + e.message);
  }
  if (ck) {
    if (r.status === 429) { const old = PCACHE.get(ck); if (old) return reply(old, 'STALE'); }
    else if (r.ok && /json/i.test(r.headers.get('content-type') || '')) {
      const buf = await r.arrayBuffer();
      if (buf.byteLength < 1.5e6) {
        PCACHE.set(ck, { t: Date.now(), buf, url: r.url, ct: r.headers.get('content-type') });
        if (PCACHE.size > PCACHE_MAX) for (const [k, v] of PCACHE) { if (Date.now() - v.t > PCACHE_KEEP || PCACHE.size > PCACHE_MAX) PCACHE.delete(k); else break; }
      }
      return reply({ buf, url: r.url, ct: r.headers.get('content-type') }, 'MISS');
    }
  }
  const hd = { ...out, 'x-final-url': r.url, 'content-type': r.headers.get('content-type') || 'application/octet-stream', 'cache-control': r.ok ? 'public, max-age=300' : 'no-store' };
  const cs = (q.get('cs') || (r.headers.get('content-type') || '').match(/charset=([\w-]+)/i)?.[1] || '').toLowerCase();
  const isText = /^text\/|json|xml|javascript/.test(hd['content-type']);
  if (isText && cs && cs !== 'utf-8' && cs !== 'utf8') {
    try { return new Response(new TextDecoder(cs).decode(await r.arrayBuffer()), { status: r.status, headers: { ...hd, 'content-type': 'text/html; charset=utf-8' } }); }
    catch (e) { return fail(502, '不支持的编码：' + cs); }
  }
  return new Response(r.body, { status: r.status, headers: hd });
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
    if (url.pathname === '/_p' || url.pathname.startsWith('/_p/')) return genericProxy(req, url, cors);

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
