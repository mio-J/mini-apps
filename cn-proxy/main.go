// cnproxy：跑在大陆服务器上的小型转发代理，给只对大陆开放的小说站用。
//
// 用法：cnproxy -listen <Tailscale 地址>:8791,127.0.0.1:8791 -allow <域名1>,<域名2>
//
//	GET /p?url=<目标网址>&k=<密钥>[&ua=mobile|pc|<自定义UA>][&ref=<Referer>]
//	GET /ping
//
// 响应：原样返回目标页面的字节（不做编码转换，由前端按 charset 解码），头里带 x-final-url（跳转后的最终地址）。
// 安全：必须带密钥；只允许 -allow 里列出的域名（含子域名）；拒绝内网/本机地址；建议只监听 Tailscale 地址，不要暴露公网。
package main

import (
	"context"
	"crypto/subtle"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

var uas = map[string]string{
	"mobile": "Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.0 Mobile/15E148 Safari/604.1",
	"pc":     "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/141.0.0.0 Safari/537.36",
}

var origins = []string{"https://mio-j.github.io", "http://localhost", "http://127.0.0.1"}

func originOK(o string) bool {
	for _, a := range origins {
		if o == a || strings.HasPrefix(o, a+":") {
			return true
		}
	}
	return false
}

func privateIP(ip net.IP) bool {
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() ||
		(ip.To4() != nil && ip.To4()[0] == 100 && ip.To4()[1]&0xC0 == 64) // 100.64.0.0/10（含 Tailscale 地址）
}

func main() {
	listen := flag.String("listen", "127.0.0.1:8791", "监听地址，逗号分隔")
	key := flag.String("key", os.Getenv("CNPROXY_KEY"), "访问密钥（也可用环境变量 CNPROXY_KEY）")
	allow := flag.String("allow", "", "允许访问的域名（含子域名），逗号分隔")
	flag.Parse()
	if *key != "" && len(*key) < 12 {
		log.Fatal("密钥太短（至少 12 位）；不需要密钥就留空（只在 Tailscale 内网里用时）")
	}
	hosts := strings.Split(strings.ToLower(*allow), ",")
	allowed := func(h string) bool {
		h = strings.ToLower(h)
		for _, a := range hosts {
			a = strings.TrimSpace(a)
			if a != "" && (h == a || strings.HasSuffix(h, "."+a)) {
				return true
			}
		}
		return false
	}
	// 拨号时再检查一次目标 IP，避免通过 DNS 指向内网（重定向后同样适用）
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	client := &http.Client{Timeout: 25 * time.Second}
	client.Transport = &http.Transport{
		DialContext: func(c2 context.Context, network, addr string) (net.Conn, error) {
			host, port, _ := net.SplitHostPort(addr)
			ips, err := net.DefaultResolver.LookupIPAddr(c2, host)
			if err != nil {
				return nil, err
			}
			for _, ip := range ips {
				if privateIP(ip.IP) {
					return nil, fmt.Errorf("拒绝连接内网地址 %s", ip.IP)
				}
			}
			return dialer.DialContext(c2, network, net.JoinHostPort(ips[0].IP.String(), port))
		},
		MaxIdleConns: 20, IdleConnTimeout: 60 * time.Second, TLSHandshakeTimeout: 10 * time.Second,
	}
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return fmt.Errorf("跳转太多次")
		}
		if !allowed(req.URL.Hostname()) {
			return fmt.Errorf("跳转到了不在白名单的域名：%s", req.URL.Hostname())
		}
		return nil
	}

	var mu sync.Mutex
	hits := map[string][]time.Time{}
	limited := func(ip string) bool { // 每个来源 IP 每分钟最多 120 次
		mu.Lock()
		defer mu.Unlock()
		now := time.Now()
		l := hits[ip][:0]
		for _, t := range hits[ip] {
			if now.Sub(t) < time.Minute {
				l = append(l, t)
			}
		}
		l = append(l, now)
		hits[ip] = l
		return len(l) > 120
	}

	mux := http.NewServeMux()
	cors := func(w http.ResponseWriter, r *http.Request) {
		if o := r.Header.Get("Origin"); originOK(o) {
			w.Header().Set("Access-Control-Allow-Origin", o)
			w.Header().Set("Vary", "Origin")
		}
		w.Header().Set("Access-Control-Expose-Headers", "x-final-url,x-cnproxy")
		w.Header().Set("x-cnproxy", "1")
	}
	mux.HandleFunc("/ping", func(w http.ResponseWriter, r *http.Request) {
		cors(w, r)
		fmt.Fprint(w, `{"ok":1}`)
	})
	mux.HandleFunc("/p", func(w http.ResponseWriter, r *http.Request) {
		cors(w, r)
		fail := func(code int, msg string) { http.Error(w, `{"error":"`+msg+`"}`, code) }
		if r.Method == http.MethodOptions {
			w.WriteHeader(204)
			return
		}
		q := r.URL.Query()
		if *key != "" && subtle.ConstantTimeCompare([]byte(q.Get("k")), []byte(*key)) != 1 {
			fail(403, "密钥不对")
			return
		}
		if ip, _, _ := net.SplitHostPort(r.RemoteAddr); limited(ip) {
			fail(429, "请求太频繁")
			return
		}
		u, err := url.Parse(q.Get("url"))
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
			fail(400, "无效的 url")
			return
		}
		if !allowed(u.Hostname()) {
			fail(403, "这个域名不在白名单里："+u.Hostname())
			return
		}
		req, _ := http.NewRequestWithContext(r.Context(), http.MethodGet, u.String(), nil)
		ua := q.Get("ua")
		if ua == "" {
			ua = "mobile"
		}
		if v, ok := uas[ua]; ok {
			ua = v
		}
		req.Header.Set("User-Agent", ua)
		req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9")
		if ref := q.Get("ref"); ref != "" {
			req.Header.Set("Referer", ref)
		}
		resp, err := client.Do(req)
		if err != nil {
			fail(502, "目标站点连不上："+strings.ReplaceAll(err.Error(), `"`, "'"))
			return
		}
		defer resp.Body.Close()
		w.Header().Set("Content-Type", resp.Header.Get("Content-Type"))
		w.Header().Set("x-final-url", resp.Request.URL.String())
		w.Header().Set("Cache-Control", "public, max-age=300")
		w.WriteHeader(resp.StatusCode)
		io.Copy(w, io.LimitReader(resp.Body, 20<<20))
	})

	errc := make(chan error, 4)
	for _, a := range strings.Split(*listen, ",") {
		a = strings.TrimSpace(a)
		go func(a string) {
			log.Println("监听", a)
			errc <- (&http.Server{Addr: a, Handler: mux, ReadHeaderTimeout: 10 * time.Second}).ListenAndServe()
		}(a)
	}
	log.Fatal(<-errc)
}
