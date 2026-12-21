//go:build windows

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"feishubot/internal/fs"
)

// 允许 Claude 使用的工具：读、搜、联网、在工作目录里写，以及 feishu 命令。不放开任意命令。
const allowedTools = "Read,Glob,Grep,WebSearch,WebFetch,Write,Edit,Bash(feishu *)"

type run struct {
	cancel  context.CancelFunc
	stdin   io.WriteCloser
	started time.Time
	title   string // 任务的第一句话，/tasks 里显示
	lastAct string // 最近一步在做什么
	stopped bool
}

type session struct {
	mu   sync.Mutex
	st   state
	cur  *run
	chat string // 用户的私聊 chat_id（收到过消息后才知道）
}

var sess = &session{}

func userLine(text string) string {
	b, _ := json.Marshal(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": text}})
	return string(b) + "\n"
}

// submit 把一条消息交给会话：有任务在跑就插话进去，没有就开一个新任务。
// 返回 true 表示是插话。
func (s *session) submit(chat, msgID, text string, silent bool) (steered bool) {
	s.mu.Lock()
	if chat != "" {
		s.chat = chat
	}
	chat = s.chat
	if r := s.cur; r != nil && !r.stopped {
		_, err := io.WriteString(r.stdin, userLine(text))
		s.mu.Unlock()
		if err == nil {
			if msgID != "" {
				cli.Do("POST", "/im/v1/messages/"+msgID+"/reactions", []byte(`{"reaction_type":{"emoji_type":"Get"}}`))
			}
			return true
		}
		s.mu.Lock() // 写失败说明进程正好结束了，当作新任务
		s.cur = nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Hour)
	title := text
	if strings.HasPrefix(title, "[") {
		if i := strings.Index(title, "]\n"); i >= 0 {
			title = title[i+2:]
		}
	}
	r := &run{cancel: cancel, started: time.Now(), title: clipRunes(title, 30)}
	s.cur = r
	st := s.st
	s.mu.Unlock()
	go s.execute(ctx, r, st, chat, msgID, text, silent)
	return false
}

func clipRunes(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

type event struct {
	Type    string `json:"type"`
	Subtype string `json:"subtype"`
	Result  string `json:"result"`
	IsError bool   `json:"is_error"`
	Message struct {
		Content []struct {
			Type  string          `json:"type"`
			Text  string          `json:"text"`
			Name  string          `json:"name"`
			Input json.RawMessage `json:"input"`
		} `json:"content"`
	} `json:"message"`
}

func describeTool(name string, in json.RawMessage) string {
	var m map[string]any
	json.Unmarshal(in, &m)
	for _, k := range []string{"command", "file_path", "pattern", "url", "query", "description"} {
		if v, ok := m[k].(string); ok && v != "" {
			return name + "：" + clipRunes(v, 60)
		}
	}
	return name
}

func killTree(pid int) {
	k := exec.Command("taskkill", "/PID", fmt.Sprint(pid), "/T", "/F")
	k.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x08000000} // 不弹命令行窗口
	k.Run()
}

func (s *session) execute(ctx context.Context, r *run, st state, chat, msgID, text string, silent bool) {
	defer r.cancel()
	var rid string
	if msgID != "" {
		if out, err := cli.Do("POST", "/im/v1/messages/"+msgID+"/reactions", []byte(`{"reaction_type":{"emoji_type":"OnIt"}}`)); err == nil {
			var o struct {
				Data struct {
					ID string `json:"reaction_id"`
				} `json:"data"`
			}
			json.Unmarshal(out, &o)
			rid = o.Data.ID
		}
	}
	finish := func() {
		s.mu.Lock()
		if s.cur == r {
			s.cur = nil
		}
		s.mu.Unlock()
		if rid != "" {
			cli.Do("DELETE", "/im/v1/messages/"+msgID+"/reactions/"+rid, nil)
		}
	}
	say := func(t string) {
		if err := cli.SendText(chat, t); err != nil {
			logf("发送失败: %v", err)
		}
	}

	args := []string{"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose",
		"--model", cfg.Model, "--permission-mode", "acceptEdits", "--allowedTools", allowedTools,
		"--setting-sources", "project", "--append-system-prompt-file", filepath.Join(cfg.Workspace, "PERSONA.md")}
	if st.Started {
		args = append(args, "--resume", st.ID)
	} else {
		args = append(args, "--session-id", st.ID)
	}
	cmd := exec.Command(claude, args...)
	cmd.Dir = cfg.Workspace
	cmd.Env = append(os.Environ(), "PATH="+filepath.Join(os.Getenv("LOCALAPPDATA"), "feishu-bot")+";"+os.Getenv("PATH"))
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x08000000}
	in, _ := cmd.StdinPipe()
	out, _ := cmd.StdoutPipe()
	var errTail tail
	cmd.Stderr = &errTail
	if err := cmd.Start(); err != nil {
		finish()
		say("没能启动 Claude：" + err.Error())
		return
	}
	s.mu.Lock()
	r.stdin = in
	s.mu.Unlock()
	go func() { <-ctx.Done(); killTree(cmd.Process.Pid) }()
	logf("任务开始：%s", r.title)
	io.WriteString(in, userLine(text))

	events := make(chan event, 16)
	go func() {
		sc := bufio.NewScanner(out)
		sc.Buffer(make([]byte, 1<<20), 16<<20)
		for sc.Scan() {
			var e event
			if json.Unmarshal(sc.Bytes(), &e) == nil {
				events <- e
			}
		}
		close(events)
	}()

	progress := time.NewTicker(time.Minute)
	defer progress.Stop()
	lastNote := time.Now()
	var closing <-chan time.Time // 出结果后等几秒，没有后续就关闭输入让进程退出
	delivered := 0
loop:
	for {
		select {
		case e, ok := <-events:
			if !ok {
				break loop
			}
			closing = nil
			switch e.Type {
			case "assistant":
				for _, b := range e.Message.Content {
					if b.Type == "tool_use" {
						s.mu.Lock()
						r.lastAct = describeTool(b.Name, b.Input)
						s.mu.Unlock()
					}
				}
			case "result":
				if !st.Started {
					st.Started = true
					s.mu.Lock()
					s.st.Started = true
					saveState(s.st)
					s.mu.Unlock()
				}
				reply := strings.TrimSpace(e.Result)
				logf("收到结果 %d 字", len([]rune(reply)))
				if e.IsError && reply == "" {
					reply = "处理出错了，请再试一次。"
				}
				if silent && strings.EqualFold(strings.Trim(reply, " .。!！"), "skip") {
					logf("本次主动联系选择不打扰")
					delivered = -1000
				} else if reply != "" {
					say(reply)
					delivered++
				} else if !silent {
					say("（已处理，没有文字回复）")
					delivered++
				}
				closing = time.After(4 * time.Second)
			}
		case <-closing:
			in.Close()
			closing = nil
		case <-progress.C:
			s.mu.Lock()
			act, stopped := r.lastAct, r.stopped
			s.mu.Unlock()
			if !stopped && time.Since(r.started) > 2*time.Minute && time.Since(lastNote) > 4*time.Minute && !silent {
				lastNote = time.Now()
				say(fmt.Sprintf("还在处理中（已用 %s）。最近在做：%s。想停的话发 /stop。", dur(time.Since(r.started)), orDash(act)))
			}
		}
	}
	cmd.Wait()
	s.mu.Lock()
	stopped := r.stopped
	s.mu.Unlock()
	finish()
	switch {
	case stopped:
		say("好的，已经停下了。")
	case ctx.Err() != nil:
		say("这个任务超过 6 小时的上限，被我强行结束了。")
	case delivered == 0:
		msg := strings.TrimSpace(errTail.String())
		logf("claude 没有产出结果: %s", msg)
		if strings.Contains(msg, "No conversation found") { // 会话文件丢了：换一个新会话，下次从头开始
			s.mu.Lock()
			s.st = state{ID: newUUID()}
			saveState(s.st)
			s.mu.Unlock()
			say("之前的会话记录找不到了，我换了一个新会话，请再说一遍。")
		} else if !silent {
			say("处理出错了：\n```\n" + clipRunes(msg, 500) + "\n```")
		}
	}
	logf("任务结束（%s）", dur(time.Since(r.started)))
}

func orDash(s string) string {
	if s == "" {
		return "（暂无）"
	}
	return s
}

func dur(d time.Duration) string {
	d = d.Round(time.Second)
	if d >= time.Hour {
		return fmt.Sprintf("%d小时%d分", int(d.Hours()), int(d.Minutes())%60)
	}
	if d >= time.Minute {
		return fmt.Sprintf("%d分%d秒", int(d.Minutes()), int(d.Seconds())%60)
	}
	return fmt.Sprintf("%d秒", int(d.Seconds()))
}

type tail struct {
	mu sync.Mutex
	b  []byte
}

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	t.b = append(t.b, p...)
	if len(t.b) > 4000 {
		t.b = t.b[len(t.b)-4000:]
	}
	t.mu.Unlock()
	return len(p), nil
}
func (t *tail) String() string { t.mu.Lock(); defer t.mu.Unlock(); return string(t.b) }

// ---------- 命令 ----------
func (s *session) command(chat, t string) (handled bool) {
	f := strings.Fields(strings.ToLower(t))
	if len(f) == 0 {
		return false
	}
	reply := func(x string) { cli.SendText(chat, x) }
	switch f[0] {
	case "/stop", "/停止", "停止":
		s.mu.Lock()
		r := s.cur
		if r != nil {
			r.stopped = true
		}
		s.mu.Unlock()
		if r == nil {
			reply("现在没有在跑的任务。")
		} else {
			r.cancel()
		}
	case "/new", "/reset", "新会话":
		s.mu.Lock()
		if s.cur != nil {
			s.mu.Unlock()
			reply("有任务正在运行，先发 /stop 停掉它，再开新会话。")
			return true
		}
		s.st = state{ID: newUUID()}
		saveState(s.st)
		s.mu.Unlock()
		reply("好的，已开启新会话，之前的上下文不再带着了。")
	case "/status", "/tasks", "状态", "/任务":
		s.mu.Lock()
		r, id, started := s.cur, s.st.ID, s.st.Started
		var line string
		if r != nil {
			line = fmt.Sprintf("**正在运行**：「%s」已用 %s，最近在做：%s", r.title, dur(time.Since(r.started)), orDash(r.lastAct))
		} else {
			line = "当前没有在跑的任务。"
		}
		s.mu.Unlock()
		n := len(fs.LoadReminders())
		reply(fmt.Sprintf("%s\n会话 `%s`（已建立：%v），模型 `%s`，定时任务 %d 条，主动联系：%s。", line, id[:8], started, cfg.Model, n, onOff(proactiveOn())))
	case "/proactive", "/主动":
		if len(f) > 1 && (f[1] == "on" || f[1] == "off" || f[1] == "开" || f[1] == "关") {
			setProactive(f[1] == "on" || f[1] == "开")
			reply("好的，主动联系已" + map[bool]string{true: "开启", false: "关闭"}[proactiveOn()] + "。")
		} else {
			reply("主动联系目前：" + onOff(proactiveOn()) + "。发 `/proactive on` 或 `/proactive off` 切换。")
		}
	case "/help", "/帮助":
		reply("**命令**\n- `/stop` 停掉当前任务\n- `/status` 看任务和会话状态\n- `/new` 开新会话\n- `/proactive on|off` 开关主动联系\n\n任务进行中直接发消息，我会把它当作补充或修改，马上转向。")
	default:
		return false
	}
	return true
}

func onOff(b bool) string {
	if b {
		return "开"
	}
	return "关"
}
