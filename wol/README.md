# 远程开机（ESP32 页面）

把界面放进单片机里，由单片机自己提供 `/pc` 页面。页面和接口同源（都是 `http://100.126.173.54`），所以**不需要服务器、不需要给接口加跨域头**。

> 为什么不能放在 GitHub Pages：Pages 是 https，浏览器禁止 https 页面去请求 http 接口（混合内容拦截），加了 CORS 也一样。

## 文件
- `esp32-pc.html`：单文件页面（约 14.7KB，不依赖任何外部资源）。
- `esp32_pc_page.h`：同一个页面的 gzip 版 C 数组（约 6KB），直接放进固件。由 `esp32-pc.html` 生成。

## 固件里要做的
1. 把 `GET /pc` 的响应体换成 `PC_PAGE_GZ`（`PC_PAGE_GZ_LEN` 字节）。
2. 响应头加：`Content-Type: text/html; charset=utf-8` 和 `Content-Encoding: gzip`。
3. 其余接口（`/pc/list` `/pc/wake` `/pc/add` `/pc/del`）和 `X-PC: 1` 校验保持不变。页面发请求时本来就带这个头。
4. 浏览器会顺带请求 `/favicon.ico`，返回 404 或 204 即可。

esp_http_server 示例：

```c
#include "esp32_pc_page.h"
static esp_err_t pc_page(httpd_req_t *r) {
  httpd_resp_set_type(r, "text/html; charset=utf-8");
  httpd_resp_set_hdr(r, "Content-Encoding", "gzip");
  httpd_resp_set_hdr(r, "Cache-Control", "no-cache");
  return httpd_resp_send(r, (const char *)PC_PAGE_GZ, PC_PAGE_GZ_LEN);
}
```

Arduino `WebServer` 示例：

```cpp
#include "esp32_pc_page.h"
server.on("/pc", HTTP_GET, [](){
  server.sendHeader("Content-Encoding", "gzip");
  server.sendHeader("Cache-Control", "no-cache");
  server.send_P(200, "text/html; charset=utf-8", (const char*)PC_PAGE_GZ, PC_PAGE_GZ_LEN);
});
```

## 使用
手机开着 Tailscale，Safari 打开 `http://100.126.173.54/pc`，可以「添加到主屏幕」。

## 重新生成
改了 `esp32-pc.html` 后，重新生成 `esp32_pc_page.h`（gzip 后转成 C 数组）。
