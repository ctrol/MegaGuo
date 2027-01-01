//go:build ios

package core

import (
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// 保持文件引用，避免 os.File 的终结器关闭仍被 fd 2 使用的描述符。
var stderrSink *os.File

// redirectStderr 把进程标准错误重定向到 logs/native-stderr.log。
// Go 运行时遇到 fatal error 时会直接向 fd 2 输出原因与 goroutine 栈后
// 触发 SIGABRT 终止进程；这些内容不会出现在系统崩溃报告的调用栈里，
// 保存下来才能在下次启动时看到具体是哪条路径触发了致命错误。
// 每次启动把上一份轮换为 native-stderr.log.1，便于崩溃后重新打开应用时读取。
func redirectStderr(directory string) {
	if directory == "" {
		return
	}
	dir := filepath.Join(directory, "logs")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return
	}
	path := filepath.Join(dir, "native-stderr.log")
	prev := path + ".1"
	_ = os.Remove(prev)
	_ = os.Rename(path, prev)
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return
	}
	if err := unix.Dup2(int(file.Fd()), 2); err != nil {
		_ = file.Close()
		return
	}
	stderrSink = file
}
