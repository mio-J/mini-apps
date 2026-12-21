//go:build windows

package main

import (
	"os"
	"syscall"
)

// feishu.exe 按 GUI 子系统构建（-H=windowsgui），这样被没有控制台的程序（后台运行的 Claude）调用时
// Windows 不会为它新建一个黑色命令行窗口。代价是默认没有控制台：
//   - 被重定向到管道/文件时（Claude 的调用方式）标准输出本来就有效，直接用；
//   - 在终端里手动运行时标准输出无效，这里接上父进程的控制台，输出才看得到。
func init() {
	var attached bool
	fix := func(id int, f **os.File, flag int) {
		h, err := syscall.GetStdHandle(id)
		if err == nil && h != 0 && h != syscall.InvalidHandle {
			return
		}
		if !attached {
			syscall.NewLazyDLL("kernel32.dll").NewProc("AttachConsole").Call(^uintptr(0)) // ATTACH_PARENT_PROCESS
			attached = true
		}
		if c, err := os.OpenFile("CONOUT$", flag, 0); err == nil {
			*f = c
		}
	}
	fix(syscall.STD_OUTPUT_HANDLE, &os.Stdout, os.O_WRONLY)
	fix(syscall.STD_ERROR_HANDLE, &os.Stderr, os.O_WRONLY)
}
