package core

import (
	"runtime/debug"
)

// clearMemoryCaches 在系统内存警告或切到后台时释放可重建的内存缓存，
// 帮助 iOS 后台低内存配额下避免被系统终止进程。
func (engine *nativeEngine) clearMemoryCaches() error {
	if engine == nil {
		return nil
	}
	if engine.covers != nil {
		engine.covers.clearMemory()
	}
	debug.FreeOSMemory()
	return nil
}
