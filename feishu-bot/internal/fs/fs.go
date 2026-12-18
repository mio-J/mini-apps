// Package fs 封装飞书（Lark 国际版）开放平台的最小调用：配置、tenant token、通用请求、发消息、上传下载。
package fs

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type Config struct {
	AppID     string `json:"appId"`
	AppSecret string `json:"appSecret"`
	Domain    string `json:"domain"`      // "lark"（国际版，默认）或 "feishu"
	AllowOpen string `json:"allowOpenId"` // 只响应这个人的私聊
	Model     string `json:"model"`       // 传给 claude --model
	Workspace string `json:"workspace"`   // 助手工作目录
}

func Home() string { h, _ := os.UserHomeDir(); return h }
func Dir() string  { return filepath.Join(Home(), ".feishu-bot") }

func LoadConfig() (*Config, error) {
	b, err := os.ReadFile(filepath.Join(Dir(), "config.json"))
	if err != nil {
		return nil, fmt.Errorf("读取配置失败: %w", err)
	}
	var c Config
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, err
	}
	if c.Domain == "" {
		c.Domain = "lark"
	}
	if c.Model == "" {
		c.Model = "sonnet"
	}
	if c.Workspace == "" {
		c.Workspace = filepath.Join(Dir(), "workspace")
	}
	return &c, nil
}

func (c *Config) Base() string {
	if c.Domain == "feishu" {
		return "https://open.feishu.cn"
	}
	return "https://open.larksuite.com"
}

type Client struct {
	C   *Config
	mu  sync.Mutex
	tok string
	exp time.Time
	h   *http.Client
}

func New(c *Config) *Client { return &Client{C: c, h: &http.Client{Timeout: 60 * time.Second}} }

func (x *Client) Token() (string, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.tok != "" && time.Now().Before(x.exp) {
		return x.tok, nil
	}
	b, _ := json.Marshal(map[string]string{"app_id": x.C.AppID, "app_secret": x.C.AppSecret})
	r, err := x.h.Post(x.C.Base()+"/open-apis/auth/v3/tenant_access_token/internal", "application/json", bytes.NewReader(b))
	if err != nil {
		return "", err
	}
	defer r.Body.Close()
	var o struct {
		Code   int    `json:"code"`
		Msg    string `json:"msg"`
		Token  string `json:"tenant_access_token"`
		Expire int    `json:"expire"`
	}
	json.NewDecoder(r.Body).Decode(&o)
	if o.Code != 0 {
		return "", fmt.Errorf("获取 token 失败: %d %s", o.Code, o.Msg)
	}
	x.tok, x.exp = o.Token, time.Now().Add(time.Duration(o.Expire-120)*time.Second)
	return x.tok, nil
}

// Do 发起一次请求，返回原始响应体；飞书业务错误（code != 0）以 error 形式带上响应体。
func (x *Client) Do(method, path string, body []byte) ([]byte, error) {
	tok, err := x.Token()
	if err != nil {
		return nil, err
	}
	path = fixPath(path)
	if !strings.HasPrefix(path, "/open-apis/") {
		path = "/open-apis" + path
	}
	req, _ := http.NewRequest(method, x.C.Base()+path, bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+tok)
	if body != nil {
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
	}
	return x.finish(req)
}

func (x *Client) finish(req *http.Request) ([]byte, error) {
	r, err := x.h.Do(req)
	if err != nil {
		return nil, err
	}
	defer r.Body.Close()
	out, _ := io.ReadAll(r.Body)
	var e struct {
		Code int `json:"code"`
	}
	if json.Unmarshal(out, &e) == nil && e.Code != 0 {
		return out, fmt.Errorf("飞书返回错误 code=%d: %s", e.Code, string(out))
	}
	if r.StatusCode >= 400 && e.Code == 0 {
		return out, fmt.Errorf("HTTP %d: %s", r.StatusCode, string(out))
	}
	return out, nil
}

// ReceiveType 按 id 前缀猜测 receive_id_type
func ReceiveType(id string) string {
	switch {
	case strings.HasPrefix(id, "oc_"):
		return "chat_id"
	case strings.HasPrefix(id, "ou_"):
		return "open_id"
	case strings.HasPrefix(id, "on_"):
		return "union_id"
	case strings.Contains(id, "@"):
		return "email"
	}
	return "user_id"
}

func (x *Client) send(to, msgType, content string) ([]byte, error) {
	b, _ := json.Marshal(map[string]string{"receive_id": to, "msg_type": msgType, "content": content})
	return x.Do("POST", "/im/v1/messages?receive_id_type="+ReceiveType(to), b)
}

// SendText 以 Markdown 富文本（post/md）发送，自动按长度切段
func (x *Client) SendText(to, text string) error {
	for _, part := range Chunk(text, 6000) {
		c, _ := json.Marshal(map[string]any{"zh_cn": map[string]any{"content": [][]map[string]string{{{"tag": "md", "text": part}}}}})
		if _, err := x.send(to, "post", string(c)); err != nil {
			return err
		}
	}
	return nil
}

func Chunk(s string, n int) []string {
	r := []rune(strings.TrimSpace(s))
	if len(r) == 0 {
		return []string{"（空）"}
	}
	var out []string
	for len(r) > n {
		cut := n
		for i := n; i > n*2/3; i-- { // 尽量在换行处断开
			if r[i] == '\n' {
				cut = i
				break
			}
		}
		out = append(out, string(r[:cut]))
		r = []rune(strings.TrimLeft(string(r[cut:]), "\n"))
	}
	return append(out, string(r))
}

func (x *Client) upload(path string, fields map[string]string, file, name string) (string, error) {
	f, err := os.Open(file)
	if err != nil {
		return "", err
	}
	defer f.Close()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	for k, v := range fields {
		w.WriteField(k, v)
	}
	fw, _ := w.CreateFormFile(name, filepath.Base(file))
	io.Copy(fw, f)
	w.Close()
	tok, err := x.Token()
	if err != nil {
		return "", err
	}
	req, _ := http.NewRequest("POST", x.C.Base()+path, &buf)
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", w.FormDataContentType())
	out, err := x.finish(req)
	if err != nil {
		return "", err
	}
	var o struct {
		Data struct {
			ImageKey string `json:"image_key"`
			FileKey  string `json:"file_key"`
		} `json:"data"`
	}
	json.Unmarshal(out, &o)
	if o.Data.ImageKey != "" {
		return o.Data.ImageKey, nil
	}
	return o.Data.FileKey, nil
}

func (x *Client) SendImage(to, file string) error {
	k, err := x.upload("/open-apis/im/v1/images", map[string]string{"image_type": "message"}, file, "image")
	if err != nil {
		return err
	}
	c, _ := json.Marshal(map[string]string{"image_key": k})
	_, err = x.send(to, "image", string(c))
	return err
}

func (x *Client) SendFile(to, file string) error {
	k, err := x.upload("/open-apis/im/v1/files", map[string]string{"file_type": "stream", "file_name": filepath.Base(file)}, file, "file")
	if err != nil {
		return err
	}
	c, _ := json.Marshal(map[string]string{"file_key": k})
	_, err = x.send(to, "file", string(c))
	return err
}

// Download 下载消息里的图片/文件资源到 out
func (x *Client) Download(messageID, key, typ, out string) error {
	tok, err := x.Token()
	if err != nil {
		return err
	}
	req, _ := http.NewRequest("GET", fmt.Sprintf("%s/open-apis/im/v1/messages/%s/resources/%s?type=%s", x.C.Base(), messageID, key, typ), nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	r, err := x.h.Do(req)
	if err != nil {
		return err
	}
	defer r.Body.Close()
	if r.StatusCode != 200 {
		b, _ := io.ReadAll(io.LimitReader(r.Body, 500))
		return fmt.Errorf("下载失败 HTTP %d: %s", r.StatusCode, b)
	}
	os.MkdirAll(filepath.Dir(out), 0o755)
	f, err := os.Create(out)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = io.Copy(f, r.Body)
	return err
}

// fixPath 纠正 Git Bash 把 "/im/v1/..." 改写成 "C:/Program Files/Git/im/v1/..." 的情况，并保证以 / 开头
func fixPath(p string) string {
	if i := strings.Index(p, "/Git/"); i >= 0 && strings.Contains(p[:i], ":") {
		p = p[i+len("/Git"):]
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return p
}
