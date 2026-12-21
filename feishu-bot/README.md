# 飞书机器人 ⇄ 长期 Claude 会话

在飞书里私聊机器人，由一条长期存在的 Claude(Sonnet) 会话回复；Go 实现，Windows 后台运行，空闲约 20 MB。

- `cmd/bot`：后台程序。飞书 WebSocket 长连接收消息 → `claude -p --resume` 处理（任务进行中再发消息会被当作插话）→ 把结果发回飞书。含 `/stop` `/status` `/new` `/proactive` 命令、定时提醒、主动联系。
- `cmd/feishu`：给 Claude 在命令行里调用飞书的工具（发消息/图片/文件、读文档、通用 API、定时提醒）。
- `workspace/`：助手的工作目录模板。`PERSONA.md` 是人设（喜多，改编自 chanhoan/anime-persona-skills），`.claude/skills/feishu` 是飞书 skill。

## 配置与安装（Windows）

1. 创建 `%USERPROFILE%\.feishu-bot\config.json`（密钥只放这里，不要提交）：

       {"appId":"cli_xxx","appSecret":"…","domain":"lark","allowOpenId":"ou_xxx","model":"sonnet"}

   `domain` 为 `lark`（国际版）或 `feishu`；`allowOpenId` 是唯一允许对话的用户。
2. 构建并安装：

       go build -ldflags="-s -w -H=windowsgui" -o feishu-bot.exe ./cmd/bot
       go build -ldflags="-s -w -H=windowsgui" -o feishu.exe ./cmd/feishu     # 也要用 windowsgui：Claude 在后台调用它时才不会弹命令行窗口

   把两个 exe 放进 `%LOCALAPPDATA%\feishu-bot\`，把 `workspace/` 复制到 `%USERPROFILE%\.feishu-bot\workspace\`，
   并在 `HKCU\Software\Microsoft\Windows\CurrentVersion\Run` 写入 `FeishuBot` 指向 feishu-bot.exe。

Claude 只被放开：读文件、搜索、联网、在工作目录写文件、`feishu` 命令；没有放开任意 Bash。
