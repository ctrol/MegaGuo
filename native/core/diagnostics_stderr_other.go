//go:build !ios

package core

// 桌面与测试环境不重定向标准错误，避免影响开发输出与测试日志。
func redirectStderr(_ string) {}
