package fs

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Reminder 是一条定时任务：到点后机器人会把 Prompt 作为指令交给 Claude 处理，再把结果发给用户。
type Reminder struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"` // once | daily
	At        string `json:"at"`   // once: "2006-01-02 15:04"；daily: "15:04"
	Prompt    string `json:"prompt"`
	LastFired string `json:"lastFired,omitempty"` // daily: 上次触发的日期
}

var remMu sync.Mutex

func remPath() string { return filepath.Join(Dir(), "reminders.json") }

func LoadReminders() []Reminder {
	var r []Reminder
	if b, err := os.ReadFile(remPath()); err == nil {
		json.Unmarshal(b, &r)
	}
	return r
}

func saveReminders(r []Reminder) error {
	b, _ := json.MarshalIndent(r, "", " ")
	tmp := remPath() + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, remPath())
}

// UpdateReminders 读-改-写，避免机器人和命令行互相覆盖
func UpdateReminders(f func([]Reminder) []Reminder) error {
	remMu.Lock()
	defer remMu.Unlock()
	return saveReminders(f(LoadReminders()))
}

func AddReminder(kind, at, prompt string) (Reminder, error) {
	switch kind {
	case "once":
		if _, err := time.ParseInLocation("2006-01-02 15:04", at, time.Local); err != nil {
			return Reminder{}, fmt.Errorf("once 的时间格式应为 \"2006-01-02 15:04\"，例如 \"2026-12-20 09:30\"")
		}
	case "daily":
		if _, err := time.Parse("15:04", at); err != nil {
			return Reminder{}, fmt.Errorf("daily 的时间格式应为 \"15:04\"，例如 \"09:00\"")
		}
	default:
		return Reminder{}, fmt.Errorf("kind 只能是 once 或 daily")
	}
	r := Reminder{ID: fmt.Sprintf("r%d", time.Now().UnixNano()/1e6%1e9), Kind: kind, At: at, Prompt: prompt}
	return r, UpdateReminders(func(l []Reminder) []Reminder { return append(l, r) })
}
