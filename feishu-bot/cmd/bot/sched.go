//go:build windows

package main

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"sync"
	"time"

	"feishubot/internal/fs"
)

// 主动联系：在活跃时段内，隔一段时间随机地让 Claude 决定“要不要找用户聊几句”。
type proState struct {
	Enabled       bool   `json:"enabled"`
	LastUser      int64  `json:"lastUser"`
	LastProactive int64  `json:"lastProactive"`
	Day           string `json:"day"`
	Count         int    `json:"count"`
}

var (
	proMu sync.Mutex
	pro   = proState{Enabled: true}
)

func proPath() string { return filepath.Join(fs.Dir(), "proactive.json") }
func loadPro() {
	if b, err := os.ReadFile(proPath()); err == nil {
		json.Unmarshal(b, &pro)
	}
}
func savePro()          { b, _ := json.Marshal(pro); os.WriteFile(proPath(), b, 0o644) }
func proactiveOn() bool { proMu.Lock(); defer proMu.Unlock(); return pro.Enabled }
func setProactive(on bool) {
	proMu.Lock()
	pro.Enabled = on
	savePro()
	proMu.Unlock()
}
func touchUser() {
	proMu.Lock()
	pro.LastUser = time.Now().Unix()
	savePro()
	proMu.Unlock()
}

func inHours(now time.Time) bool {
	m := now.Hour()*60 + now.Minute()
	return m >= 10*60 && m < 22*60 // 10:00–22:00
}

// scheduler 每分钟检查一次：到期的定时任务、以及是否该主动联系。
func scheduler() {
	loadPro()
	for {
		time.Sleep(time.Minute)
		fireReminders()
		maybeProactive()
	}
}

func fireReminders() {
	now := time.Now()
	var due []fs.Reminder
	fs.UpdateReminders(func(l []fs.Reminder) []fs.Reminder {
		var keep []fs.Reminder
		for _, r := range l {
			switch r.Kind {
			case "once":
				t, err := time.ParseInLocation("2006-01-02 15:04", r.At, time.Local)
				if err == nil && !now.Before(t) {
					if now.Sub(t) < 6*time.Hour { // 电脑关机错过太久的就不补了
						due = append(due, r)
					}
					continue
				}
			case "daily":
				t, err := time.ParseInLocation("2006-01-02 15:04", now.Format("2006-01-02")+" "+r.At, time.Local)
				today := now.Format("2006-01-02")
				if err == nil && !now.Before(t) && r.LastFired != today {
					r.LastFired = today
					if now.Sub(t) < 3*time.Hour {
						due = append(due, r)
					}
				}
			}
			keep = append(keep, r)
		}
		return keep
	})
	for _, r := range due {
		sess.mu.Lock()
		chat := sess.chat
		sess.mu.Unlock()
		if chat == "" {
			chat = userChat()
		}
		if chat == "" {
			continue
		}
		logf("触发定时任务 %s", r.ID)
		sess.submit(chat, "", fmt.Sprintf("[定时任务触发 %s]\n%s\n（这是你之前替用户设好的定时任务，现在到点了。按任务内容完成，并用你自己的口吻把结果告诉用户。）", now.Format("2006-01-02 15:04"), r.Prompt), false)
	}
}

func userChat() string {
	b, err := os.ReadFile(filepath.Join(fs.Dir(), "chat_id"))
	if err != nil {
		return ""
	}
	return string(b)
}

func maybeProactive() {
	now := time.Now()
	proMu.Lock()
	defer proMu.Unlock()
	if !pro.Enabled || !inHours(now) {
		return
	}
	if today := now.Format("2006-01-02"); pro.Day != today {
		pro.Day, pro.Count = today, 0
	}
	const maxPerDay = 3
	idleMin := (now.Unix() - pro.LastUser) / 60
	gapMin := (now.Unix() - pro.LastProactive) / 60
	if pro.Count >= maxPerDay || idleMin < 40 || gapMin < 150 || rand.Intn(45) != 0 { // 平均每 45 分钟抽一次签
		return
	}
	sess.mu.Lock()
	busy := sess.cur != nil
	chat := sess.chat
	sess.mu.Unlock()
	if busy {
		return
	}
	if chat == "" {
		chat = userChat()
	}
	if chat == "" {
		return
	}
	pro.LastProactive = now.Unix()
	pro.Count++
	savePro()
	logf("触发主动联系（今天第 %d 次）", pro.Count)
	go sess.submit(chat, "", fmt.Sprintf("[主动联系机会 %s，用户已经 %d 分钟没有说话]\n你可以主动找用户聊几句：关心近况，跟进之前聊过的事，分享一个有趣的发现，或提醒他休息。像朋友顺口搭话一样，一两句话，别像通知，也别问太多问题。\n如果你觉得现在不适合打扰（比如他刚说过要专心忙、没什么可聊的），就只回复 SKIP 这四个字母，什么都不要多说。", now.Format("2006-01-02 15:04 Mon"), idleMin), true)
}
