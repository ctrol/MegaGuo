package main

/*
#include <stdlib.h>
*/
import "C"
import (
	"duanjuapp/native/core"
	"runtime"
	"runtime/debug"
)

func init() {
	switch runtime.GOOS {
	case "android":
		debug.SetGCPercent(150)
		debug.SetMemoryLimit(96 << 20)
		if cores := runtime.NumCPU(); cores > 4 {
			runtime.GOMAXPROCS(4)
		}
	case "ios":
		// iOS 后台（尤其开启后台播放时）可用内存远小于前台，Go 堆必须设软上限，
		// 否则长期运行后堆随 GC 阈值翻倍，容易被系统按内存压力整进程终止。
		debug.SetGCPercent(100)
		debug.SetMemoryLimit(128 << 20)
	}
}

//export DuanjuRequest
func DuanjuRequest(input *C.char) *C.char {
	if input == nil {
		return C.CString(`{"ok":false,"error":"请求为空"}`)
	}
	return C.CString(core.NativeRequest(C.GoString(input)))
}

func main() {}
