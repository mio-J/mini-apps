// feishu：给 Claude 在命令行里调用飞书的小工具（输出 JSON，便于阅读）。
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"feishubot/internal/fs"
)

const usage = `用法：
  feishu api <GET|POST|PUT|PATCH|DELETE> <路径> [JSON请求体]   通用调用，路径可省略 /open-apis 前缀，查询参数直接写在路径里
  feishu send <chat_id|open_id> <文本>                        发 Markdown 消息
  feishu send-image <chat_id|open_id> <图片路径>
  feishu send-file <chat_id|open_id> <文件路径>
  feishu download <message_id> <file_key> <image|file> <保存路径>
  feishu doc-read <文档token>                                 读取云文档纯文本
  feishu scopes                                               查看本应用已开通的权限
  feishu remind add once  "2026-12-20 09:30" "到点后要做的事/要对用户说的话"   一次性定时
  feishu remind add daily "09:00" "每天这个时间要做的事"                    每天定时
  feishu remind list                                          查看所有定时任务
  feishu remind del <id>                                      删除一个定时任务`

func pretty(b []byte) {
	var o bytes.Buffer
	if json.Indent(&o, b, "", "  ") == nil {
		fmt.Println(o.String())
	} else {
		fmt.Println(string(b))
	}
}

func die(err error) {
	fmt.Fprintln(os.Stderr, "错误:", err)
	os.Exit(1)
}

func main() {
	a := os.Args[1:]
	if len(a) == 0 {
		fmt.Println(usage)
		return
	}
	cfg, err := fs.LoadConfig()
	if err != nil {
		die(err)
	}
	c := fs.New(cfg)
	need := func(n int) {
		if len(a) < n {
			fmt.Fprintln(os.Stderr, usage)
			os.Exit(2)
		}
	}
	switch a[0] {
	case "api":
		need(3)
		var body []byte
		if len(a) > 3 {
			body = []byte(a[3])
		}
		out, err := c.Do(strings.ToUpper(a[1]), a[2], body)
		pretty(out)
		if err != nil {
			die(err)
		}
	case "send":
		need(3)
		if err := c.SendText(a[1], strings.Join(a[2:], " ")); err != nil {
			die(err)
		}
		fmt.Println("已发送")
	case "send-image":
		need(3)
		if err := c.SendImage(a[1], a[2]); err != nil {
			die(err)
		}
		fmt.Println("已发送")
	case "send-file":
		need(3)
		if err := c.SendFile(a[1], a[2]); err != nil {
			die(err)
		}
		fmt.Println("已发送")
	case "download":
		need(5)
		if err := c.Download(a[1], a[2], a[3], a[4]); err != nil {
			die(err)
		}
		fmt.Println("已保存到", a[4])
	case "doc-read":
		need(2)
		out, err := c.Do("GET", "/docx/v1/documents/"+a[1]+"/raw_content", nil)
		var o struct {
			Data struct {
				Content string `json:"content"`
			} `json:"data"`
		}
		json.Unmarshal(out, &o)
		if err != nil {
			pretty(out)
			die(err)
		}
		fmt.Println(o.Data.Content)
	case "remind":
		need(2)
		switch a[1] {
		case "add":
			need(5)
			r, err := fs.AddReminder(a[2], a[3], strings.Join(a[4:], " "))
			if err != nil {
				die(err)
			}
			fmt.Printf("已添加 %s（%s %s）\n", r.ID, r.Kind, r.At)
		case "list":
			l := fs.LoadReminders()
			if len(l) == 0 {
				fmt.Println("（没有定时任务）")
			}
			for _, r := range l {
				fmt.Printf("%s  %s %s  %s\n", r.ID, r.Kind, r.At, r.Prompt)
			}
		case "del":
			need(3)
			n := 0
			fs.UpdateReminders(func(l []fs.Reminder) []fs.Reminder {
				var o []fs.Reminder
				for _, r := range l {
					if r.ID == a[2] {
						n++
					} else {
						o = append(o, r)
					}
				}
				return o
			})
			fmt.Println("已删除", n, "条")
		default:
			fmt.Fprintln(os.Stderr, usage)
			os.Exit(2)
		}
	case "scopes":
		out, err := c.Do("GET", "/application/v6/scopes", nil)
		if err != nil {
			pretty(out)
			die(err)
		}
		var o struct {
			Data struct {
				Scopes []struct {
					Scope string `json:"scope_name"`
					Grant int    `json:"grant_status"`
				} `json:"scopes"`
			} `json:"data"`
		}
		json.Unmarshal(out, &o)
		for _, s := range o.Data.Scopes {
			if s.Grant == 1 {
				fmt.Println(s.Scope)
			}
		}
	default:
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
}
