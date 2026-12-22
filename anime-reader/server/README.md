# 追番的服务端（KazumiWeb）

追番应用只把「搜源 / 取集数 / 解析视频地址」交给服务端，其余（Bangumi 资料、封面、视频流量）都由手机直接处理。

1. 在服务器上跑 KazumiWeb：`docker run -d --name kazumiweb --restart unless-stopped --network host -v kazumi-data:/data ghcr.io/0chencc/kazumiweb:latest`
   （KazumiWeb 没有认证，务必用防火墙只放行本机 / Tailscale。）
2. 服务器连不上 GitHub 时，规则仓库拉不下来，用 `POST /api/rules/import`（`{"json": <规则>}`）把 KazumiRules 里的规则逐条导入。
3. `kz_cors.py`：给 8333 补上跨域头（含 Range / 预检），监听 127.0.0.1:8445，再用 `tailscale serve --bg --https=8444 http://127.0.0.1:8445` 发布。
4. 在应用「我的」里把解析服务地址填成 `https://<机器名>.<tailnet>.ts.net:8444`。
