package core

import (
	"os"
	"path/filepath"
	"testing"
)

func TestNativeBTEngineDoesNotCreatePieceCompletionDatabase(t *testing.T) {
	dir := t.TempDir()
	engine, err := newNativeBTEngine(dir)
	if err != nil {
		t.Fatalf("newNativeBTEngine: %v", err)
	}
	defer engine.Close()
	for _, name := range []string{".torrent.db", ".torrent.db-wal", ".torrent.db-shm"} {
		path := filepath.Join(dir, "bt", name)
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("BT 引擎不应创建分片完成数据库 %s（err=%v）", path, err)
		}
	}
}

func TestDownloaderCreatesBTEngineLazily(t *testing.T) {
	downloader := &Downloader{}
	if downloader.loadedBT() != nil {
		t.Fatal("未使用 BT 时不应初始化引擎")
	}
	if _, ok := downloader.BTStatus("abc"); ok {
		t.Fatal("未初始化 BT 引擎时不应返回任务状态")
	}
	if _, err := downloader.btClient(); err == nil {
		t.Fatal("缺少缓存目录时不应创建 BT 引擎")
	}
}
