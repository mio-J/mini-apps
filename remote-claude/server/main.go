//go:build windows

// 远程 Claude 电脑端服务（Go 重写版，仅标准库）。
// 只监听 Tailscale 地址；读取 ~/.claude 下的会话记录并流式推送；通过控制台接口向 Claude 窗口发送按键。
package main

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"
)

//go:embed index.html
var indexHTML []byte

//go:embed manifest.webmanifest
var manifest []byte

//go:embed icon.png
var iconPNG []byte

const port = "8765"

var (
	home     = func() string { h, _ := os.UserHomeDir(); return h }()
	sessDir  = filepath.Join(home, ".claude", "sessions")
	projDir  = filepath.Join(home, ".claude", "projects")
	claudeEx = filepath.Join(home, ".local", "bin", "claude.exe")
	logFile  *os.File
	streams  int32
)

func logf(format string, a ...any) {
	if logFile != nil {
		fmt.Fprintf(logFile, "%s %s\n", time.Now().Format("2006-01-02 15:04:05"), fmt.Sprintf(format, a...))
	}
}

// ---------------- Windows 控制台接口 ----------------
var (
	k32          = syscall.NewLazyDLL("kernel32.dll")
	pAttach      = k32.NewProc("AttachConsole")
	pFree        = k32.NewProc("FreeConsole")
	pCreateFile  = k32.NewProc("CreateFileW")
	pWriteIn     = k32.NewProc("WriteConsoleInputW")
	pReadChars   = k32.NewProc("ReadConsoleOutputCharacterW")
	pReadAttr    = k32.NewProc("ReadConsoleOutputAttribute")
	pCSBI        = k32.NewProc("GetConsoleScreenBufferInfo")
	pOpenProcess = k32.NewProc("OpenProcess")
	pCloseHandle = k32.NewProc("CloseHandle")
	pMutex       = k32.NewProc("CreateMutexW")
	pSetWS       = k32.NewProc("SetProcessWorkingSetSize")
	pCurProc     = k32.NewProc("GetCurrentProcess")
	conMu        sync.Mutex
)

type inputRecord struct {
	EventType uint16
	_         uint16
	KeyDown   int32
	Repeat    uint16
	VK        uint16
	Scan      uint16
	Char      uint16
	Ctrl      uint32
}
type csbi struct {
	SizeX, SizeY, CurX, CurY int16
	Attr                     uint16
	L, T, R, B               int16
	MaxX, MaxY               int16
}

func withConsole(pid uint32, fn func() error) error {
	conMu.Lock()
	defer conMu.Unlock()
	pFree.Call()
	if r, _, e := pAttach.Call(uintptr(pid)); r == 0 {
		return fmt.Errorf("AttachConsole 失败: %v", e)
	}
	defer pFree.Call()
	return fn()
}

func openCon(name string) (uintptr, error) {
	p, _ := syscall.UTF16PtrFromString(name)
	h, _, e := pCreateFile.Call(uintptr(unsafe.Pointer(p)), 0xC0000000, 3, 0, 3, 0, 0)
	if h == ^uintptr(0) {
		return 0, fmt.Errorf("打开 %s 失败: %v", name, e)
	}
	return h, nil
}

type screen struct {
	lines []string
	units [][]uint16
	cells [][]uint16
}

func readScreen(pid uint32) (*screen, error) {
	sc := &screen{}
	err := withConsole(pid, func() error {
		h, err := openCon("CONOUT$")
		if err != nil {
			return err
		}
		defer pCloseHandle.Call(h)
		var info csbi
		pCSBI.Call(h, uintptr(unsafe.Pointer(&info)))
		W := int(info.R-info.L) + 1
		if W <= 0 || W > 1000 {
			return fmt.Errorf("异常的控制台宽度 %d", W)
		}
		buf := make([]uint16, W)
		at := make([]uint16, W)
		for y := info.T; y <= info.B; y++ {
			var n, m uint32
			coord := uintptr(uint32(uint16(info.L)) | uint32(uint16(y))<<16)
			pReadChars.Call(h, uintptr(unsafe.Pointer(&buf[0])), uintptr(W), coord, uintptr(unsafe.Pointer(&n)))
			pReadAttr.Call(h, uintptr(unsafe.Pointer(&at[0])), uintptr(W), coord, uintptr(unsafe.Pointer(&m)))
			units := append([]uint16(nil), buf[:n]...)
			var cells []uint16
			for _, a := range at[:m] {
				if a&0x200 == 0 { // 宽字符的后半格不对应字符
					cells = append(cells, a)
				}
			}
			for len(cells) < len(units) {
				cells = append(cells, 7)
			}
			sc.units = append(sc.units, units)
			sc.cells = append(sc.cells, cells)
			sc.lines = append(sc.lines, strings.TrimRight(string(utf16.Decode(units)), " \x00"))
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	for len(sc.lines) > 0 && strings.TrimSpace(sc.lines[len(sc.lines)-1]) == "" {
		n := len(sc.lines) - 1
		sc.lines, sc.units, sc.cells = sc.lines[:n], sc.units[:n], sc.cells[:n]
	}
	return sc, nil
}

type keyDef struct {
	vk   uint16
	ch   uint16
	ctrl uint32
}

var keys = map[string]keyDef{
	"enter": {0x0D, '\r', 0}, "esc": {0x1B, 0x1b, 0}, "tab": {0x09, '\t', 0}, "shift-tab": {0x09, 0, 0x10},
	"up": {0x26, 0, 0}, "down": {0x28, 0, 0}, "left": {0x25, 0, 0}, "right": {0x27, 0, 0},
	"pgup": {0x21, 0, 0}, "pgdn": {0x22, 0, 0}, "backspace": {0x08, 0x08, 0},
	"ctrl-c": {0x43, 0x03, 0x08}, "ctrl-o": {0x4F, 0x0f, 0x08},
}

func writeRecords(pid uint32, recs []inputRecord) error {
	return withConsole(pid, func() error {
		h, err := openCon("CONIN$")
		if err != nil {
			return err
		}
		defer pCloseHandle.Call(h)
		for i := 0; i < len(recs); i += 256 {
			j := i + 256
			if j > len(recs) {
				j = len(recs)
			}
			var n uint32
			if r, _, e := pWriteIn.Call(h, uintptr(unsafe.Pointer(&recs[i])), uintptr(j-i), uintptr(unsafe.Pointer(&n))); r == 0 {
				return fmt.Errorf("WriteConsoleInput 失败: %v", e)
			}
		}
		return nil
	})
}

func rec(down int32, vk, ch uint16, ctrl uint32) inputRecord {
	return inputRecord{EventType: 1, KeyDown: down, Repeat: 1, VK: vk, Char: ch, Ctrl: ctrl}
}

func sendText(pid uint32, text string) error {
	var recs []inputRecord
	for _, u := range utf16.Encode([]rune(strings.NewReplacer("\r\n", " ", "\r", " ", "\n", " ").Replace(text))) {
		recs = append(recs, rec(1, 0, u, 0), rec(0, 0, u, 0))
	}
	if len(recs) == 0 {
		return nil
	}
	return writeRecords(pid, recs)
}

func sendKey(pid uint32, name string) error {
	if name == "send-now" { // Ctrl+Enter：把排队中的消息立即发出（终端用 CSI u 编码表示）
		return sendText(pid, "\x1b[13;5u")
	}
	k, ok := keys[name]
	if !ok {
		return fmt.Errorf("未知按键")
	}
	return writeRecords(pid, []inputRecord{rec(1, k.vk, k.ch, k.ctrl), rec(0, k.vk, k.ch, k.ctrl)})
}

func alive(pid uint32) bool {
	h, _, _ := pOpenProcess.Call(0x1000, 0, uintptr(pid))
	if h == 0 {
		return false
	}
	pCloseHandle.Call(h)
	return true
}

// ---------------- 会话 ----------------
type Session struct {
	Pid       uint32 `json:"pid"`
	SessionID string `json:"sessionId"`
	Name      string `json:"name"`
	Cwd       string `json:"cwd"`
	Status    string `json:"status"`
	UpdatedAt int64  `json:"updatedAt"`
	StartedAt int64  `json:"startedAt"`
	Kind      string `json:"kind"`
}

func readSession(path string) (*Session, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}
	var s Session
	if json.Unmarshal(b, &s) != nil || s.Kind != "interactive" || !alive(s.Pid) {
		return nil, false
	}
	return &s, true
}

func sessions() []Session {
	files, _ := filepath.Glob(filepath.Join(sessDir, "*.json"))
	out := []Session{}
	for _, f := range files {
		if s, ok := readSession(f); ok {
			out = append(out, *s)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UpdatedAt > out[j].UpdatedAt })
	return out
}

func findSession(pid uint32) *Session {
	s, ok := readSession(filepath.Join(sessDir, strconv.Itoa(int(pid))+".json"))
	if !ok {
		return nil
	}
	return s
}

func recentDirs() []string {
	files, _ := filepath.Glob(filepath.Join(sessDir, "*.json"))
	type row struct {
		t int64
		c string
	}
	var rows []row
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		var s Session
		if json.Unmarshal(b, &s) == nil && s.Cwd != "" {
			rows = append(rows, row{s.UpdatedAt, s.Cwd})
		}
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].t > rows[j].t })
	seen := map[string]bool{}
	out := []string{}
	for _, r := range rows {
		if seen[r.c] {
			continue
		}
		if st, err := os.Stat(r.c); err == nil && st.IsDir() {
			seen[r.c] = true
			out = append(out, r.c)
		}
	}
	if len(out) > 12 {
		out = out[:12]
	}
	return out
}

func newWindow(cwd string) (*Session, error) {
	if st, err := os.Stat(cwd); err != nil || !st.IsDir() {
		return nil, fmt.Errorf("目录不存在：%s", cwd)
	}
	if _, err := os.Stat(claudeEx); err != nil {
		return nil, fmt.Errorf("找不到 claude.exe")
	}
	// 直接调用 CreateProcess：不带 STARTF_USESTDHANDLES，让 claude 使用新控制台自己的键盘/屏幕。
	// （用 os/exec 会把空设备 NUL 接到它的标准输入上，claude 发现不是交互终端就会立刻退出。）
	exe, _ := syscall.UTF16PtrFromString(claudeEx)
	cmdline, _ := syscall.UTF16PtrFromString(`"` + claudeEx + `"`)
	dir, _ := syscall.UTF16PtrFromString(cwd)
	var si syscall.StartupInfo
	si.Cb = uint32(unsafe.Sizeof(si))
	var pi syscall.ProcessInformation
	if err := syscall.CreateProcess(exe, cmdline, nil, nil, false, 0x10 /* CREATE_NEW_CONSOLE */, nil, dir, &si, &pi); err != nil {
		return nil, err
	}
	syscall.CloseHandle(pi.Thread)
	pid := pi.ProcessId
	exited := make(chan struct{})
	go func() {
		syscall.WaitForSingleObject(pi.Process, syscall.INFINITE)
		syscall.CloseHandle(pi.Process)
		close(exited)
	}()
	for i := 0; i < 60; i++ {
		select {
		case <-exited:
			return nil, fmt.Errorf("claude 启动后立刻退出了")
		case <-time.After(500 * time.Millisecond):
		}
		if s := findSession(pid); s != nil {
			return s, nil
		}
	}
	return nil, fmt.Errorf("窗口已打开，但 15 秒内没等到会话注册，请刷新列表")
}

// ---------------- 会话记录解析 ----------------
type Item struct {
	K    string `json:"k"`
	T    string `json:"t,omitempty"`
	ID   string `json:"id,omitempty"`
	Name string `json:"name,omitempty"`
	Arg  string `json:"arg,omitempty"`
	Err  bool   `json:"err,omitempty"`
	Q    bool   `json:"q,omitempty"` // 排队中的消息：Claude 还在忙时发出，尚未被接收
	U    string `json:"u"`
	O    int64  `json:"o,omitempty"`
}

type block struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
	IsError   bool            `json:"is_error"`
}
type entry struct {
	Type        string `json:"type"`
	IsSidechain bool   `json:"isSidechain"`
	IsMeta      bool   `json:"isMeta"`
	IsCompact   bool   `json:"isCompactSummary"`
	UUID        string `json:"uuid"`
	Message     struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`
	Operation string          `json:"operation"`
	Reason    string          `json:"reason"`
	Timestamp string          `json:"timestamp"`
	Content   json.RawMessage `json:"content"` // queue-operation 的内容是字符串，其他类型的条目可能是别的形状，所以先不解码
}

var cmdName = regexp.MustCompile(`(?s)^\s*<command-name>(.*?)</command-name>`)

func clip(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return string(r[:n])
	}
	return s
}

func blocks(raw json.RawMessage) []block {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return nil
	}
	if raw[0] == '"' {
		var s string
		json.Unmarshal(raw, &s)
		return []block{{Type: "text", Text: s}}
	}
	var bs []block
	json.Unmarshal(raw, &bs)
	return bs
}

func parseEntry(line []byte) []Item {
	var e entry
	if json.Unmarshal(line, &e) != nil || e.IsSidechain || e.IsMeta {
		return nil
	}
	if e.IsCompact {
		return []Item{{K: "note", T: "上下文已压缩", U: e.UUID + ":0"}}
	}
	var out []Item
	switch e.Type {
	case "queue-operation":
		// 忙的时候发的消息：enqueue=入队，remove=被接收（absorbed_mid_turn）或被取消；dequeue 之后会出现一条普通用户消息
		var txt string
		json.Unmarshal(e.Content, &txt)
		txt = strings.TrimSpace(txt)
		if txt == "" || strings.HasPrefix(txt, "<") {
			return nil
		}
		id := fmt.Sprintf("q:%s:%s", e.Operation, e.Timestamp)
		switch e.Operation {
		case "enqueue":
			return []Item{{K: "u", T: txt, Q: true, U: id}}
		case "remove":
			k := "qdrop"
			if e.Reason == "absorbed_mid_turn" {
				k = "qdone"
			}
			return []Item{{K: k, T: txt, U: id}}
		}
		return nil
	case "user":
		for _, b := range blocks(e.Message.Content) {
			switch b.Type {
			case "text":
				x := b.Text
				if m := cmdName.FindStringSubmatch(x); m != nil {
					out = append(out, Item{K: "note", T: m[1]})
					continue
				}
				if strings.HasPrefix(strings.TrimLeft(x, " \t\r\n"), "<") || strings.TrimSpace(x) == "" {
					continue
				}
				if strings.HasPrefix(x, "[Request interrupted") {
					out = append(out, Item{K: "note", T: "已中断"})
					continue
				}
				out = append(out, Item{K: "u", T: x})
			case "tool_result":
				var txt string
				c := bytes.TrimSpace(b.Content)
				if len(c) > 0 && c[0] == '"' {
					json.Unmarshal(c, &txt)
				} else if len(c) > 0 && c[0] == '[' {
					var parts []block
					json.Unmarshal(c, &parts)
					var ss []string
					for _, p := range parts {
						ss = append(ss, p.Text)
					}
					txt = strings.Join(ss, "\n")
				}
				out = append(out, Item{K: "res", ID: b.ToolUseID, T: clip(txt, 4000), Err: b.IsError})
			}
		}
	case "assistant":
		for _, b := range blocks(e.Message.Content) {
			if b.Type == "text" && strings.TrimSpace(b.Text) != "" {
				out = append(out, Item{K: "a", T: b.Text})
			} else if b.Type == "tool_use" {
				var in map[string]any
				json.Unmarshal(b.Input, &in)
				arg := ""
				for _, k := range []string{"command", "file_path", "pattern", "url", "query", "description", "prompt"} {
					if s, ok := in[k].(string); ok && s != "" {
						arg = s
						break
					}
				}
				out = append(out, Item{K: "tool", ID: b.ID, Name: b.Name, Arg: clip(arg, 1500)})
			}
		}
	}
	for i := range out {
		out[i].U = fmt.Sprintf("%s:%d", e.UUID, i)
	}
	return out
}

func sessionFile(sid string) string {
	if sid == "" {
		return ""
	}
	m, _ := filepath.Glob(filepath.Join(projDir, "*", sid+".jsonl"))
	if len(m) == 0 {
		return ""
	}
	return m[0]
}

// tailItems 取 path 里 end 字节之前最近的 n 个条目。返回 条目、最早一行的起始偏移（到头为 0）、是否到头、实际结束偏移
func tailItems(path string, end int64, n int) ([]Item, int64, bool, int64) {
	const maxBack = 4_000_000
	start := end - maxBack
	if start < 0 {
		start = 0
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, true, end
	}
	defer f.Close()
	data := make([]byte, end-start)
	nr, _ := f.ReadAt(data, start)
	data = data[:nr]
	if len(data) > 0 && data[len(data)-1] != '\n' { // 最后一行还没写完，留给流式部分
		cut := bytes.LastIndexByte(data, '\n') + 1
		end = start + int64(cut)
		data = data[:cut]
	}
	type ent struct {
		pos int64
		ln  []byte
	}
	var ents []ent
	pos := start
	for _, ln := range bytes.Split(data, []byte{'\n'}) {
		ents = append(ents, ent{pos, ln})
		pos += int64(len(ln)) + 1
	}
	if start > 0 && len(ents) > 0 {
		ents = ents[1:] // 开头那行可能被截断
	}
	var items []Item
	first := end
	broke := false
	for i := len(ents) - 1; i >= 0; i-- {
		if len(bytes.TrimSpace(ents[i].ln)) == 0 {
			continue
		}
		its := parseEntry(ents[i].ln)
		if its == nil {
			continue
		}
		for k := range its {
			its[k].O = ents[i].pos
		}
		items = append(its, items...)
		first = ents[i].pos
		if len(items) >= n {
			broke = true
			break
		}
	}
	items = dedupeQueued(items)
	reached := true
	if broke {
		reached = false
	} else {
		reached = start == 0
		if !reached && len(ents) > 0 {
			first = ents[0].pos
		}
	}
	if reached {
		first = 0
	}
	return items, first, reached, end
}

// ---------------- 从屏幕识别：权限确认、建议 ----------------
var optRe = regexp.MustCompile(`^\s*(❯|>)?[\s\x{a0}]*(\d{1,2})[.)][\s\x{a0}]+(.+?)\s*$`)

type Opt struct {
	N     int    `json:"n"`
	Label string `json:"label"`
}
type Prompt struct {
	Q    string   `json:"q"`
	Ctx  []string `json:"ctx"`
	Opts []Opt    `json:"opts"`
	Sel  int      `json:"sel"`
}

func parsePrompt(lines []string) *Prompt {
	n := len(lines)
	i := n - 1
	for i >= 0 && !optRe.MatchString(lines[i]) {
		i--
	}
	if i < 0 || i < n-16 {
		return nil
	}
	type g struct {
		idx int
		sel bool
		n   int
		lab string
	}
	var group []g
	for i >= 0 {
		if m := optRe.FindStringSubmatch(lines[i]); m != nil {
			num, _ := strconv.Atoi(m[2])
			group = append(group, g{i, m[1] != "", num, m[3]})
			i--
		} else if strings.TrimSpace(lines[i]) == "" && len(group) > 0 {
			i--
		} else if len(group) > 0 && strings.HasPrefix(lines[i], "   ") && strings.TrimSpace(lines[i]) != "" {
			i--
		} else {
			break
		}
	}
	for a, b := 0, len(group)-1; a < b; a, b = a+1, b-1 {
		group[a], group[b] = group[b], group[a]
	}
	if len(group) < 2 {
		return nil
	}
	hasSel := false
	for _, x := range group {
		hasSel = hasSel || x.sel
	}
	if !hasSel {
		return nil
	}
	for k := range group {
		if group[k].n != group[0].n+k {
			return nil
		}
	}
	var ctx []string
	for j := group[0].idx - 1; j >= 0 && len(ctx) < 10; j-- {
		t := strings.TrimSpace(lines[j])
		if strings.HasPrefix(t, strings.Repeat("─", 8)) {
			break
		}
		if t != "" {
			ctx = append(ctx, t)
		}
	}
	for a, b := 0, len(ctx)-1; a < b; a, b = a+1, b-1 {
		ctx[a], ctx[b] = ctx[b], ctx[a]
	}
	p := &Prompt{Ctx: []string{}}
	if len(ctx) > 0 {
		p.Q = ctx[len(ctx)-1]
		rest := ctx[:len(ctx)-1]
		if len(rest) > 7 {
			rest = rest[len(rest)-7:]
		}
		p.Ctx = rest
	}
	for k, x := range group {
		p.Opts = append(p.Opts, Opt{x.n, clip(x.lab, 200)})
		if x.sel {
			p.Sel = k
		}
	}
	return p
}

func parseSuggest(sc *screen) string {
	var seps []int
	for i, l := range sc.lines {
		if strings.HasPrefix(strings.TrimSpace(l), "──") && strings.Count(l, "─") >= 20 {
			seps = append(seps, i)
		}
	}
	if len(seps) < 2 {
		return ""
	}
	top, bot := seps[len(seps)-2], seps[len(seps)-1]
	if bot-top < 2 || bot-top > 12 || top+1 >= len(sc.lines) {
		return ""
	}
	line := sc.lines[top+1]
	if !strings.HasPrefix(line, "❯") {
		return ""
	}
	units, cells := sc.units[top+1], sc.cells[top+1]
	idx := -1
	for k, u := range units {
		if u == '❯' || u == ' ' || u == 0xa0 {
			continue
		}
		idx = k
		break
	}
	if idx < 0 || idx >= len(cells) || cells[idx]&15 != 8 { // 灰色才是建议；自己敲的字是默认色
		return ""
	}
	txt := strings.TrimSpace(string(utf16.Decode(units[idx:])))
	if txt == "" || strings.HasPrefix(txt, `Try "`) || strings.HasPrefix(txt, "[Image") || strings.HasPrefix(txt, "Press ") { // "Press up to edit queued messages" 等系统提示不是建议
		return ""
	}
	return clip(txt, 400)
}

// ---------------- HTTP ----------------
var bindIP string

func jsonOut(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	enc.Encode(v)
}
func fail(w http.ResponseWriter, code int, msg string) {
	jsonOut(w, code, map[string]string{"error": msg})
}

func guard(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		host := r.Host
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		if host != bindIP && host != "localhost" && host != "127.0.0.1" && !strings.HasSuffix(host, ".ts.net") {
			fail(w, 403, "bad host")
			return
		}
		if o := r.Header.Get("Origin"); o != "" {
			oh := o
			if i := strings.Index(oh, "//"); i >= 0 {
				oh = oh[i+2:]
			}
			if h, _, err := net.SplitHostPort(oh); err == nil {
				oh = h
			}
			if oh != host {
				fail(w, 403, "bad origin")
				return
			}
		}
		next(w, r)
	}
}

func pidOf(r *http.Request) uint32 {
	n, _ := strconv.Atoi(r.URL.Query().Get("pid"))
	return uint32(n)
}

func static(data []byte, ctype string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", ctype)
		w.Header().Set("Cache-Control", "no-store")
		w.Write(data)
	}
}

type sseW struct {
	w  http.ResponseWriter
	fl http.Flusher
}

func (s sseW) ev(name string, v any) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.Encode(v)
	_, err := fmt.Fprintf(s.w, "event: %s\ndata: %s\n", name, bytes.TrimRight(buf.Bytes(), "\n"))
	if err == nil {
		_, err = io.WriteString(s.w, "\n")
	}
	s.fl.Flush()
	return err
}

func chat(w http.ResponseWriter, r *http.Request) {
	pid := pidOf(r)
	fl, ok := w.(http.Flusher)
	if !ok {
		return
	}
	atomic.AddInt32(&streams, 1)
	defer atomic.AddInt32(&streams, -1)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(200)
	s := sseW{w, fl}
	var sid, file, lastStatus string
	var off int64
	lastKA, lastScan := time.Now(), time.Time{}
	var lastUI string
	for {
		ses := findSession(pid)
		if ses == nil {
			s.ev("end", map[string]any{})
			return
		}
		if ses.Status != lastStatus {
			lastStatus = ses.Status
			if s.ev("status", map[string]string{"s": lastStatus}) != nil {
				return
			}
		}
		if ses.SessionID != sid { // 首次，或会话被 /clear、/resume 换掉
			sid = ses.SessionID
			file = sessionFile(sid)
			s.ev("reset", map[string]any{})
			items, before, done := []Item{}, int64(0), true
			if file != "" {
				if st, err := os.Stat(file); err == nil {
					items, before, done, off = tailItems(file, st.Size(), 100)
				}
			} else {
				off = 0
			}
			if items == nil {
				items = []Item{}
			}
			s.ev("items", map[string]any{"items": items, "init": true, "before": before, "done": done, "total": off})
		} else {
			if file == "" {
				file = sessionFile(ses.SessionID)
				off = 0
			}
			if file != "" {
				if st, err := os.Stat(file); err == nil && st.Size() > off {
					f, err := os.Open(file)
					if err == nil {
						data := make([]byte, st.Size()-off)
						n, _ := f.ReadAt(data, off)
						f.Close()
						data = data[:n]
						cut := bytes.LastIndexByte(data, '\n') + 1 // 半行留在文件里，下一轮重读
						var news []Item
						for _, ln := range bytes.Split(data[:cut], []byte{'\n'}) {
							if len(bytes.TrimSpace(ln)) > 0 {
								news = append(news, parseEntry(ln)...)
							}
						}
						off += int64(cut)
						if len(news) > 0 && s.ev("items", map[string]any{"items": news}) != nil {
							return
						}
					}
				}
			}
		}
		if time.Since(lastScan) > 1500*time.Millisecond {
			lastScan = time.Now()
			if sc, err := readScreen(pid); err == nil {
				ui := map[string]any{"prompt": parsePrompt(sc.lines), "suggest": parseSuggest(sc)}
				b, _ := json.Marshal(ui)
				if string(b) != lastUI {
					lastUI = string(b)
					if s.ev("ui", ui) != nil {
						return
					}
				}
			}
		}
		if time.Since(lastKA) > 10*time.Second {
			io.WriteString(w, ": ka\n\n")
			fl.Flush()
			lastKA = time.Now()
		}
		select {
		case <-r.Context().Done():
			return
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func history(w http.ResponseWriter, r *http.Request) {
	ses := findSession(pidOf(r))
	f := ""
	if ses != nil {
		f = sessionFile(ses.SessionID)
	}
	if f == "" {
		fail(w, 404, "没有记录")
		return
	}
	before, _ := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64)
	n, _ := strconv.Atoi(r.URL.Query().Get("n"))
	if n <= 0 || n > 400 {
		n = 80
	}
	items, first, reached, _ := tailItems(f, before, n)
	if items == nil {
		items = []Item{}
	}
	jsonOut(w, 200, map[string]any{"items": items, "before": first, "done": reached})
}

func post(w http.ResponseWriter, r *http.Request) (map[string]any, bool) {
	if r.Method != "POST" {
		fail(w, 405, "POST only")
		return nil, false
	}
	var d map[string]any
	if json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&d) != nil {
		d = map[string]any{}
	}
	return d, true
}
func num(d map[string]any, k string) uint32 {
	f, _ := d[k].(float64)
	return uint32(f)
}

func serve() {
	mux := http.NewServeMux()
	mux.HandleFunc("/", guard(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" && r.URL.Path != "/index.html" {
			fail(w, 404, "not found")
			return
		}
		static(indexHTML, "text/html; charset=utf-8")(w, r)
	}))
	mux.HandleFunc("/manifest.webmanifest", guard(static(manifest, "application/manifest+json")))
	mux.HandleFunc("/icon.png", guard(static(iconPNG, "image/png")))
	mux.HandleFunc("/api/sessions", guard(func(w http.ResponseWriter, r *http.Request) { jsonOut(w, 200, sessions()) }))
	mux.HandleFunc("/api/dirs", guard(func(w http.ResponseWriter, r *http.Request) { jsonOut(w, 200, recentDirs()) }))
	mux.HandleFunc("/api/screen", guard(func(w http.ResponseWriter, r *http.Request) {
		pid := pidOf(r)
		if findSession(pid) == nil {
			fail(w, 404, "窗口已不存在")
			return
		}
		sc, err := readScreen(pid)
		if err != nil {
			fail(w, 500, err.Error())
			return
		}
		jsonOut(w, 200, map[string]any{"lines": sc.lines})
	}))
	mux.HandleFunc("/api/chat/stream", guard(chat))
	mux.HandleFunc("/api/chat/history", guard(history))
	mux.HandleFunc("/api/new", guard(func(w http.ResponseWriter, r *http.Request) {
		d, ok := post(w, r)
		if !ok {
			return
		}
		cwd, _ := d["cwd"].(string)
		cwd = filepath.Clean(strings.Trim(strings.TrimSpace(cwd), `"`))
		logf("new %s", cwd)
		s, err := newWindow(cwd)
		if err != nil {
			logf("new 失败: %v", err)
			fail(w, 500, err.Error())
			return
		}
		jsonOut(w, 200, s)
	}))
	mux.HandleFunc("/api/send", guard(func(w http.ResponseWriter, r *http.Request) {
		d, ok := post(w, r)
		if !ok {
			return
		}
		pid := num(d, "pid")
		if findSession(pid) == nil {
			fail(w, 404, "窗口已不存在")
			return
		}
		text, _ := d["text"].(string)
		text = clip(text, 8000)
		err := sendText(pid, text)
		if enter, has := d["enter"].(bool); err == nil && (!has || enter) {
			time.Sleep(250 * time.Millisecond)
			err = sendKey(pid, "enter")
		}
		logf("send %d %d 字", pid, len([]rune(text)))
		if err != nil {
			fail(w, 500, err.Error())
			return
		}
		jsonOut(w, 200, map[string]bool{"ok": true})
	}))
	mux.HandleFunc("/api/key", guard(func(w http.ResponseWriter, r *http.Request) {
		d, ok := post(w, r)
		if !ok {
			return
		}
		pid := num(d, "pid")
		if findSession(pid) == nil {
			fail(w, 404, "窗口已不存在")
			return
		}
		name, _ := d["key"].(string)
		if _, ok := keys[name]; !ok && name != "send-now" {
			fail(w, 400, "未知按键")
			return
		}
		logf("key %d %s", pid, name)
		if err := sendKey(pid, name); err != nil {
			fail(w, 500, err.Error())
			return
		}
		jsonOut(w, 200, map[string]bool{"ok": true})
	}))

	for {
		ip := tailscaleIP()
		if ip == "" {
			time.Sleep(5 * time.Second)
			continue
		}
		bindIP = ip
		srv := &http.Server{Addr: ip + ":" + port, Handler: mux}
		logf("listening %s:%s", ip, port)
		go func() { // Tailscale 地址变了就重启监听
			for {
				time.Sleep(30 * time.Second)
				if tailscaleIP() != ip {
					srv.Close()
					return
				}
			}
		}()
		err := srv.ListenAndServe()
		logf("监听结束: %v", err)
		time.Sleep(3 * time.Second)
	}
}

func tailscaleIP() string {
	ifs, _ := net.Interfaces()
	for _, ifc := range ifs {
		addrs, _ := ifc.Addrs()
		for _, a := range addrs {
			if ipn, ok := a.(*net.IPNet); ok {
				if ip4 := ipn.IP.To4(); ip4 != nil && ip4[0] == 100 && ip4[1]&0xC0 == 64 {
					return ip4.String()
				}
			}
		}
	}
	return ""
}

func main() {
	name, _ := syscall.UTF16PtrFromString("Local\\remote-claude-server")
	if _, _, e := pMutex.Call(0, 0, uintptr(unsafe.Pointer(name))); e == syscall.Errno(183) {
		return // 已有一个在运行
	}
	dir := filepath.Join(os.Getenv("LOCALAPPDATA"), "remote-claude")
	os.MkdirAll(dir, 0o755)
	if st, err := os.Stat(filepath.Join(dir, "server.log")); err == nil && st.Size() > 1<<20 {
		os.Remove(filepath.Join(dir, "server.log"))
	}
	logFile, _ = os.OpenFile(filepath.Join(dir, "server.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	// 省内存：更积极的垃圾回收，空闲时把内存还给系统
	debug.SetGCPercent(20)
	go func() {
		for {
			time.Sleep(20 * time.Second)
			debug.FreeOSMemory()
			if atomic.LoadInt32(&streams) == 0 { // 没人连着时，让系统把用不到的页面换出去
				h, _, _ := pCurProc.Call()
				pSetWS.Call(h, ^uintptr(0), ^uintptr(0))
			}
		}
	}()
	serve()
}

// dedupeQueued：一条“排队消息”如果在同一批记录里后面又出现了同文的普通用户消息（等这一轮结束后才被处理的那种），
// 记录里就有两份——入队一份、正式一份。保留正式的，丢掉入队的，避免历史里显示两遍。
func dedupeQueued(items []Item) []Item {
	out := items[:0:0]
	for i, it := range items {
		if it.K == "u" && it.Q {
			dup := false
			for _, later := range items[i+1:] {
				if later.K == "u" && !later.Q && later.T == it.T {
					dup = true
					break
				}
			}
			if dup {
				continue
			}
		}
		out = append(out, it)
	}
	return out
}
