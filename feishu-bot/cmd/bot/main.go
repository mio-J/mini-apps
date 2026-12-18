//go:build windows

// feishu-bot：飞书私聊 ⇄ 一条长期存在的 Claude(Sonnet) 会话。
// 飞书用 WebSocket 长连接收消息（不需要公网地址）；每条消息用 `claude -p --resume <固定会话>` 处理。
package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	lark "github.com/larksuite/oapi-sdk-go/v3"
	larkcore "github.com/larksuite/oapi-sdk-go/v3/core"
	"github.com/larksuite/oapi-sdk-go/v3/event/dispatcher"
	larkim "github.com/larksuite/oapi-sdk-go/v3/service/im/v1"
	larkws "github.com/larksuite/oapi-sdk-go/v3/ws"

	"feishubot/internal/fs"
)

var (
	cfg     *fs.Config
	cli     *fs.Client
	logFile *os.File
	seenMu  sync.Mutex
	seen    = map[string]time.Time{}
	claude  = filepath.Join(fs.Home(), ".local", "bin", "claude.exe")
)

func logf(f string, a ...any) {
	if logFile != nil {
		fmt.Fprintf(logFile, "%s %s\n", time.Now().Format("01-02 15:04:05"), fmt.Sprintf(f, a...))
	}
}

func str(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func newUUID() string {
	b := make([]byte, 16)
	rand.Read(b)
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// ---------- 会话状态：固定的一条会话，直到用户说 /new ----------
type state struct {
	ID      string `json:"id"`
	Started bool   `json:"started"`
}

func statePath() string { return filepath.Join(fs.Dir(), "session.json") }
func loadState() state {
	var s state
	if b, err := os.ReadFile(statePath()); err == nil {
		json.Unmarshal(b, &s)
	}
	if s.ID == "" {
		s = state{ID: newUUID()}
		saveState(s)
	}
	return s
}
func saveState(s state) { b, _ := json.Marshal(s); os.WriteFile(statePath(), b, 0o644) }

// ---------- 接收飞书消息 ----------
var imgRe = regexp.MustCompile(`"image_key"\s*:\s*"([^"]+)"`)

func postText(content string) string {
	var p struct {
		Title   string             `json:"title"`
		Content [][]map[string]any `json:"content"`
	}
	if json.Unmarshal([]byte(content), &p) != nil {
		return ""
	}
	var sb strings.Builder
	if p.Title != "" {
		sb.WriteString(p.Title + "\n")
	}
	for _, line := range p.Content {
		for _, e := range line {
			if t, ok := e["text"].(string); ok {
				sb.WriteString(t)
			}
		}
		sb.WriteString("\n")
	}
	return strings.TrimSpace(sb.String())
}

func onMessage(_ context.Context, ev *larkim.P2MessageReceiveV1) error {
	m := ev.Event.Message
	if m == nil || ev.Event.Sender == nil || ev.Event.Sender.SenderId == nil {
		return nil
	}
	id, from := str(m.MessageId), str(ev.Event.Sender.SenderId.OpenId)
	seenMu.Lock()
	if _, dup := seen[id]; dup {
		seenMu.Unlock()
		return nil
	}
	seen[id] = time.Now()
	for k, t := range seen {
		if time.Since(t) > time.Hour {
			delete(seen, k)
		}
	}
	seenMu.Unlock()
	if str(m.ChatType) != "p2p" || (cfg.AllowOpen != "" && from != cfg.AllowOpen) {
		logf("忽略来自 %s 的消息（非白名单或非私聊）", from)
		return nil
	}
	chat, content := str(m.ChatId), str(m.Content)
	var text string
	switch str(m.MessageType) {
	case "text":
		var c struct {
			Text string `json:"text"`
		}
		json.Unmarshal([]byte(content), &c)
		text = c.Text
	case "post":
		text = postText(content)
	case "image":
		key := ""
		if mm := imgRe.FindStringSubmatch(content); mm != nil {
			key = mm[1]
		}
		p := filepath.Join(cfg.Workspace, "inbox", id+".png")
		if err := cli.Download(id, key, "image", p); err != nil {
			go cli.SendText(chat, "图片下载失败："+err.Error())
			return nil
		}
		text = "[用户发来一张图片，已保存到 " + p + "，请用 Read 查看]"
	case "file":
		var c struct {
			Key  string `json:"file_key"`
			Name string `json:"file_name"`
		}
		json.Unmarshal([]byte(content), &c)
		p := filepath.Join(cfg.Workspace, "inbox", id+"_"+filepath.Base(c.Name))
		if err := cli.Download(id, c.Key, "file", p); err != nil {
			go cli.SendText(chat, "文件下载失败："+err.Error())
			return nil
		}
		text = "[用户发来文件 " + c.Name + "，已保存到 " + p + "]"
	default:
		go cli.SendText(chat, "这种类型的消息我暂时处理不了（"+str(m.MessageType)+"），发文字、图片或文件吧。")
		return nil
	}
	// 去掉 @机器人 之类的占位
	text = strings.TrimSpace(regexp.MustCompile(`@_user_\d+`).ReplaceAllString(text, ""))
	if text == "" {
		return nil
	}
	logf("收到消息 %d 字", len([]rune(text)))
	os.WriteFile(filepath.Join(fs.Dir(), "chat_id"), []byte(chat), 0o644)
	touchUser()
	if sess.command(chat, text) {
		return nil
	}
	text = fmt.Sprintf("[飞书私聊 chat_id=%s message_id=%s 时间=%s｜保持喜多的口吻]\n%s", chat, id, time.Now().Format("2006-01-02 15:04 Mon"), text)
	if sess.submit(chat, id, text, false) {
		logf("作为插话送入正在运行的任务")
	}
	return nil
}

func main() {
	name, _ := syscall.UTF16PtrFromString("Local\\feishu-bot-claude")
	k32 := syscall.NewLazyDLL("kernel32.dll")
	if _, _, e := k32.NewProc("CreateMutexW").Call(0, 0, uintptr(unsafe.Pointer(name))); e == syscall.Errno(183) {
		return
	}
	var err error
	if cfg, err = fs.LoadConfig(); err != nil {
		return
	}
	logDir := filepath.Join(os.Getenv("LOCALAPPDATA"), "feishu-bot")
	os.MkdirAll(logDir, 0o755)
	lp := filepath.Join(logDir, "bot.log")
	if st, e := os.Stat(lp); e == nil && st.Size() > 1<<20 {
		os.Remove(lp)
	}
	logFile, _ = os.OpenFile(lp, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	os.MkdirAll(cfg.Workspace, 0o755)
	debug.SetGCPercent(30)
	go func() {
		for {
			time.Sleep(30 * time.Second)
			debug.FreeOSMemory()
		}
	}()
	cli = fs.New(cfg)
	if len(os.Args) > 2 && os.Args[1] == "--selftest" {
		selftest(os.Args[2:])
		return
	}
	sess.st = loadState()
	go scheduler()

	h := dispatcher.NewEventDispatcher("", "").OnP2MessageReceiveV1(onMessage)
	opts := []larkws.ClientOption{larkws.WithEventHandler(h), larkws.WithLogLevel(larkcore.LogLevelWarn)}
	if cfg.Domain == "feishu" {
		opts = append(opts, larkws.WithDomain(lark.FeishuBaseUrl))
	} else {
		opts = append(opts, larkws.WithDomain(lark.LarkBaseUrl))
	}
	for { // 断网/开机时网络没起来：失败了就等一会儿重连
		logf("连接飞书长连接…")
		err := larkws.NewClient(cfg.AppID, cfg.AppSecret, opts...).Start(context.Background())
		logf("长连接结束: %v", err)
		time.Sleep(10 * time.Second)
	}
}

// selftest <首条指令> [<中途插话>]：不经过飞书收消息，直接验证“任务中插话”和结果发送。
func selftest(a []string) {
	sess.st = loadState()
	chat := userChat()
	if chat == "" {
		body, _ := json.Marshal(map[string]string{"receive_id": cfg.AllowOpen, "msg_type": "text", "content": `{"text":"（自检）"}`})
		out, err := cli.Do("POST", "/im/v1/messages?receive_id_type=open_id", body)
		var o struct {
			Data struct {
				ChatID string `json:"chat_id"`
			} `json:"data"`
		}
		json.Unmarshal(out, &o)
		if err != nil || o.Data.ChatID == "" {
			logf("自检失败：拿不到 chat_id: %v", err)
			return
		}
		chat = o.Data.ChatID
		os.WriteFile(filepath.Join(fs.Dir(), "chat_id"), []byte(chat), 0o644)
	}
	if v := os.Getenv("SELFTEST_1"); v != "" {
		a = []string{v}
		if w := os.Getenv("SELFTEST_2"); w != "" {
			a = append(a, w)
		}
	}
	logf("自检开始")
	sess.submit(chat, "", a[0], false)
	if len(a) > 1 {
		time.Sleep(14 * time.Second)
		logf("自检：插话 -> %v", sess.submit(chat, "", a[1], false))
	}
	time.Sleep(3 * time.Second)
	for {
		sess.mu.Lock()
		busy := sess.cur != nil
		sess.mu.Unlock()
		if !busy {
			break
		}
		time.Sleep(time.Second)
	}
	logf("自检结束")
}
