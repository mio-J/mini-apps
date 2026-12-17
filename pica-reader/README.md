# pica-reader

纯前端漫画阅读器（PWA），基于 [picacomic-api](https://github.com/czp3009/picacomic-api) 描述的接口，签名在浏览器里用 WebCrypto 完成。

功能：分类 / 排行 / 随机 / 搜索、收藏与点赞、章节列表、上下滚动与左右翻页（含日漫方向）、断点续读、阅读历史、分流线路与画质设置。

## 线路
默认走镜像 `picaapi.go2778.com`（不校验 UA，CORS 放开，国内可直连）；可在设置里切回官方域名 `picaapi.picacomic.com`。

## 代理（可选，仅官方线路需要）
官方域名要求请求头 `User-Agent: okhttp/3.8.1`，浏览器无法可靠地设置它。直连被拒时：
1. Cloudflare → Workers & Pages → Create → 粘贴 `worker.js` → Deploy
2. 把 `https://xxx.workers.dev` 填到登录页「网络设置」或「我的 → 设置 → 代理地址」
