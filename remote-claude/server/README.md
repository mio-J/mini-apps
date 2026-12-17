# 远程 Claude 电脑端服务

用手机（经 Tailscale）操控电脑上已打开的 Claude Code 窗口。Go 实现，仅用标准库，空闲约 3 MB 内存。

- 只监听本机 Tailscale 地址的 8765 端口，没有口令，靠 Tailscale 网络本身隔离。
- 读取 `~/.claude/sessions` 与 `~/.claude/projects` 下的会话记录并流式推送；通过 Windows 控制台接口向窗口发送按键。
- 手机网页（`index.html`）、图标、manifest 都用 `go:embed` 编进程序。

构建与安装（Windows）：

    go build -ldflags="-s -w -H=windowsgui" -o remote-claude.exe .
    复制到 %LOCALAPPDATA%\remote-claude\ ，并在 HKCU\Software\Microsoft\Windows\CurrentVersion\Run 写入 RemoteClaude 启动项。
