package core

import (
	"context"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/anacrolix/torrent"
)

func TestNativeBTEngineDoesNotCreatePieceCompletionDatabase(t *testing.T) {
	dir := t.TempDir()
	engine, err := newNativeBTEngine(dir, nil, nil)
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

func TestBTDHTBootstrapContainsDirectIPs(t *testing.T) {
	addrs, err := btDHTStartingNodes("udp4")()
	if err != nil {
		t.Fatalf("btDHTStartingNodes: %v", err)
	}
	directIP := 0
	for _, addr := range addrs {
		host := addr.String()
		if strings.Contains(host, "199.59.148.96") || strings.Contains(host, "87.98.162.88") {
			directIP++
		}
	}
	if directIP == 0 {
		t.Fatal("DHT 引导节点应包含 IP 直连地址，避免 DNS 污染")
	}
}

func TestBTProxyConfig(t *testing.T) {
	socksURL, _ := url.Parse("socks5://127.0.0.1:1080")
	config := torrent.NewDefaultClientConfig()
	dialer, err := btProxyConfig(config, socksURL)
	if err != nil || dialer == nil {
		t.Fatalf("socks5 代理配置失败: %v", err)
	}
	// peer 数据连接必须保持默认直连（DialForPeerConns 不被关闭），只有
	// tracker 公告走代理；否则磁力播放的大流量传输会被代理质量拖垮。
	if !config.DialForPeerConns || config.TrackerDialContext == nil {
		t.Fatal("SOCKS5 模式应保持 peer 直连并设置 tracker 走代理")
	}

	httpURL, _ := url.Parse("http://127.0.0.1:8080")
	config = torrent.NewDefaultClientConfig()
	dialer, err = btProxyConfig(config, httpURL)
	if err != nil || dialer != nil {
		t.Fatalf("http 代理不应注册 peer 拨号器: %v", err)
	}
	if config.HTTPProxy == nil || config.DisableUTP || !config.DialForPeerConns {
		t.Fatal("HTTP 代理模式应配置 HTTPProxy、保持 uTP 与 peer 直连")
	}
}

func TestBTResolveTimeoutRecordsDiagnosticsAndRebuilds(t *testing.T) {
	oldTimeout, oldExtend := btResolveTimeout, btResolveExtend
	btResolveTimeout, btResolveExtend = 120*time.Millisecond, 50*time.Millisecond
	defer func() {
		btResolveTimeout, btResolveExtend = oldTimeout, oldExtend
	}()

	var events []diagnosticEvent
	engine, err := newNativeBTEngine(t.TempDir(), nil, func(e diagnosticEvent) {
		events = append(events, e)
	})
	if err != nil {
		t.Fatalf("newNativeBTEngine: %v", err)
	}
	defer engine.Close()

	// 不存在的随机 infoHash：无 DHT/tracker 响应时应超时并触发一次重建自愈。
	source := btSource{
		Address: btMagnetPrefix + strings.Repeat("a", 40),
		Hash:    strings.Repeat("a", 40),
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, err := engine.Resolve(ctx, source); err == nil {
		t.Fatal("无网络时应返回解析超时")
	}
	var resolveLogs, rebuilds int
	for _, e := range events {
		switch e.Event {
		case "bt.resolve":
			resolveLogs++
			if !strings.Contains(e.Message, "proxy=off") || !strings.Contains(e.Message, "result=timeout") {
				t.Fatalf("bt.resolve 诊断缺少关键字段: %s", e.Message)
			}
		case "bt.rebuild":
			rebuilds++
		}
	}
	if resolveLogs < 1 || rebuilds < 1 {
		t.Fatalf("应记录超时诊断并重建 BT 引擎，got resolve=%d rebuild=%d", resolveLogs, rebuilds)
	}
}
