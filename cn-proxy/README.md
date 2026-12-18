# cnproxy

跑在**大陆服务器**上的小型转发代理，给只对大陆 IP 开放的站点（小说阅读 App 里的「笔趣阁」源）用。纯 Go 标准库，单个可执行文件。

```
cnproxy -listen <Tailscale 地址>:8791,127.0.0.1:8791 -allow <域名1>,<域名2>     # 密钥用环境变量 CNPROXY_KEY
GET /p?url=<目标网址>&k=<密钥>[&ua=mobile|pc|<UA>][&ref=<Referer>]
GET /ping
```

- 原样返回目标页面的字节，并带 `x-final-url`（跳转后的最终地址）；字符编码由前端按页面声明解码。
- 安全：默认不要密钥（只监听 Tailscale 内网；需要时可用 CNPROXY_KEY 开启）；只允许 `-allow` 里的域名（含子域名，跳转后同样检查）；拒绝内网/本机/Tailscale 地址；每个来源每分钟 120 次。
- **不要暴露到公网**：建议只监听 Tailscale 地址。浏览器页面是 HTTPS，需要 HTTPS 才能调用：在服务器上用 `tailscale serve --bg --https=8443 http://127.0.0.1:8791`（需要先在 Tailscale 管理后台启用 Serve / HTTPS），手机开着 Tailscale 即可访问。
- 该代理**不处理验证码**：站点用 WAF 验证码保护的页面（如搜索）无法使用，App 里对应功能不提供。

构建：`GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -ldflags="-s -w" -o cnproxy .`

systemd 示例（可选：密钥放在 `/etc/cnproxy.env`（内容 `CNPROXY_KEY=...`），不需要就不写）：

```
[Service]
EnvironmentFile=/etc/cnproxy.env
ExecStart=/opt/cnproxy/cnproxy -listen <Tailscale 地址>:8791,127.0.0.1:8791 -allow <域名1>,<域名2>
Restart=always
```
