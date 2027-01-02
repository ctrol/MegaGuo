package core

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/anacrolix/dht/v2"
	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/metainfo"
	"github.com/anacrolix/torrent/storage"
)

// 站源磁力往往只带 1 个 tracker，移动网络下 UDP/DHT 又容易受限；
// 补充分组公共 tracker  tiers，显著加快找 peer 和首帧起播。
// 第一组使用已解析的 IP 直连地址，绕开国内 DNS 污染导致的域名解析失败。
var btExtraTrackers = [][]string{
	{
		"udp://93.158.213.92:1337/announce",
		"udp://91.216.110.53:451/announce",
		"udp://151.242.104.187:80/announce",
		"udp://23.157.120.14:6969/announce",
		"udp://209.141.59.16:6969/announce",
		"udp://185.121.168.96:1337/announce",
		"udp://34.66.57.33:80/announce",
		"http://130.239.18.158:6969/announce",
	},
	{
		"udp://tracker.opentrackr.org:1337/announce",
		"udp://tracker.opentrackr.com:1337/announce",
		"udp://open.stealth.si:80/announce",
		"udp://tracker.torrent.eu.org:451/announce",
		"udp://tracker.btzoo.eu:80/announce",
		"udp://explodie.org:6969/announce",
		"udp://tracker.theoks.net:6969/announce",
		"udp://p4p.arenabg.com:1337/announce",
		"udp://open.demonii.com:1337/announce",
		"http://bttracker.debian.org:6969/announce",
	},
}

// DHT 引导节点优先使用可直连的公网 IP，避免国内 DNS 污染让路由表始终为空；
// 运行时还会通过 DoH 解析域名补充最新地址（见 app_bt_dns.go）。
var btBootstrapHostPorts = []string{
	"108.160.162.102:6881",  // router.utorrent.com
	"52.72.53.129:6881",     // router.utorrent.com
	"103.73.161.52:6881",    // router.bittorrent.com
	"87.98.162.88:6881",     // dht.transmissionbt.com
	"212.129.33.59:6881",    // dht.transmissionbt.com
	"185.45.7.185:25401",    // dht.aelitis.com
	"54.156.25.148:6881",    // dht.aelitis.com
	"173.231.12.107:25401",  // dht.libtorrent.org
	"185.157.221.247:25401", // dht.libtorrent.org
	"128.242.240.61:6881",   // dht.utorrent.com
	"router.utorrent.com:6881",
	"router.bittorrent.com:6881",
	"dht.transmissionbt.com:6881",
	"dht.aelitis.com:6881",
	"dht.libtorrent.org:25401",
	"dht.utorrent.com:6881",
}

func btDHTStartingNodes(network string) dht.StartingNodesGetter {
	return func() ([]dht.Addr, error) {
		var addrs []dht.Addr
		seen := map[string]bool{}
		appendHostPort := func(hostPort string) {
			host, port, err := net.SplitHostPort(hostPort)
			if err != nil || host == "" || port == "" {
				return
			}
			if seen[hostPort] {
				return
			}
			seen[hostPort] = true
			if udpAddr, err := net.ResolveUDPAddr("udp", net.JoinHostPort(host, port)); err == nil {
				addrs = append(addrs, dht.NewAddr(udpAddr))
			}
		}
		for _, hostPort := range btBootstrapHostPorts {
			if host, _, err := net.SplitHostPort(hostPort); err == nil && net.ParseIP(host) != nil {
				appendHostPort(hostPort)
			}
		}
		// 域名引导节点通过 DoH 解析为 IP 直连，避免系统 DNS 污染与解析阻塞。
		for _, hostPort := range btResolvedBootstrapHostPorts() {
			appendHostPort(hostPort)
		}
		if len(addrs) == 0 {
			return nil, errors.New("没有可用的 DHT 引导节点")
		}
		return addrs, nil
	}
}

type nativeBTEngine struct {
	mu           sync.Mutex
	dataDir      string
	client       *torrent.Client
	storage      io.Closer
	torrents     map[string]*torrent.Torrent
	proxyURL     *url.URL
	proxyEnabled bool
	userTrackers [][]string
	record       func(diagnosticEvent)
}

type nativeBTTorrent struct {
	t    *torrent.Torrent
	hash string
}

func newNativeBTEngine(dataDir string, proxyURL *url.URL, record func(diagnosticEvent)) (btEngine, error) {
	return newNativeBTEngineWithTrackers(dataDir, proxyURL, record, nil)
}

func newNativeBTEngineWithTrackers(dataDir string, proxyURL *url.URL, record func(diagnosticEvent), userTrackers [][]string) (btEngine, error) {
	config := torrent.NewDefaultClientConfig()
	config.DataDir = filepath.Join(dataDir, "bt")
	// 不使用默认的 .torrent.db（SQLite/bolt）保存分片完成记录：iOS 在
	// LiveContainer 等共享容器中运行时，后台挂起期间持有 SQLite/文件锁会被
	// 系统以 0xdead10cc 终止进程。播放缓存无需跨启动保留完成状态，改用内存记录。
	storageImpl := storage.NewFileWithCompletion(
		config.DataDir,
		storage.NewMapPieceCompletion(),
	)
	config.DefaultStorage = storageImpl
	config.ListenPort = 0
	// 失效 tracker 默认退避到 30 分钟，缩短到 20 秒~3 分钟以便尽快切换可用 tracker
	config.FailedAnnounceMinInterval = 20 * time.Second
	config.FailedAnnounceMaxInterval = 3 * time.Minute
	config.DisableTrackers = false
	config.DisablePEX = false
	config.PeriodicallyAnnounceTorrentsToDht = true
	config.EstablishedConnsPerTorrent = 80
	config.HalfOpenConnsPerTorrent = 40
	config.DhtStartingNodes = btDHTStartingNodes
	// HTTP/HTTPS tracker 走 DoH 解析的 IP 直连，保留 Host/SNI；代理模式会覆盖此拨号器。
	config.TrackerDialContext = btTrackerDialContext
	dialer, err := btProxyConfig(config, proxyURL)
	if err != nil {
		_ = storageImpl.Close()
		return nil, err
	}
	client, err := torrent.NewClient(config)
	if err != nil {
		_ = storageImpl.Close()
		return nil, err
	}
	if dialer != nil {
		client.AddDialer(dialer)
	}
	return &nativeBTEngine{
		dataDir:      dataDir,
		client:       client,
		storage:      storageImpl,
		torrents:     map[string]*torrent.Torrent{},
		proxyURL:     proxyURL,
		proxyEnabled: proxyURL != nil,
		userTrackers: userTrackers,
		record:       record,
	}, nil
}

func (e *nativeBTEngine) allTrackerTiers() [][]string {
	tiers := make([][]string, 0, len(btExtraTrackers)+len(e.userTrackers))
	tiers = append(tiers, btExtraTrackers...)
	tiers = append(tiers, e.userTrackers...)
	return tiers
}

// resolvedTrackerTiers 把 UDP tracker 域名替换为 DoH 解析出的 IP，绕开国内 DNS 污染；
// HTTP/HTTPS tracker 保持域名（保留 TLS SNI 与 Host），由 TrackerDialContext 走 DoH 地址拨号。
func (e *nativeBTEngine) resolvedTrackerTiers() [][]string {
	return btResolveTrackerTiers(e.allTrackerTiers())
}

// SetExtraTrackers 热更新用户自定义 tracker，并补充给已存在的种子任务。
func (e *nativeBTEngine) SetExtraTrackers(tiers [][]string) {
	e.mu.Lock()
	e.userTrackers = tiers
	all := e.allTrackerTiers()
	handles := make([]*torrent.Torrent, 0, len(e.torrents))
	for _, handle := range e.torrents {
		handles = append(handles, handle)
	}
	e.mu.Unlock()
	resolved := btResolveTrackerTiers(all)
	for _, handle := range handles {
		handle.AddTrackers(resolved)
	}
}

func (e *nativeBTEngine) Resolve(ctx context.Context, source btSource) (btTorrent, error) {
	started := time.Now()
	for attempt := 0; attempt < 2; attempt++ {
		handle, hash, err := e.resolveOnce(ctx, source, attempt == 0)
		if err == nil {
			e.logResolve("bt.resolve", "info", hash, started, handle, nil)
			return handle, nil
		}
		stats := e.resolveStats(hash)
		if attempt == 0 && ctx.Err() == nil &&
			stats.totalPeers == 0 && stats.activePeers == 0 && stats.halfOpenPeers == 0 {
			e.logResolve("bt.resolve", "warning", hash, started, nil, err)
			e.recordMessage("bt.rebuild", "warning", "reason=stale_socket")
			if rebuildErr := e.rebuildClient(); rebuildErr != nil {
				return nil, err
			}
			continue
		}
		e.logResolve("bt.resolve", "warning", hash, started, nil, err)
		return nil, err
	}
	return nil, errors.New("获取种子信息超时，请检查磁力链接或网络")
}

func (e *nativeBTEngine) resolveOnce(ctx context.Context, source btSource, allowExtend bool) (btTorrent, string, error) {
	var (
		handle *torrent.Torrent
		hash   string
	)
	e.mu.Lock()
	if len(source.Torrent) > 0 {
		info, err := metainfo.Load(bytes.NewReader(source.Torrent))
		if err != nil {
			e.mu.Unlock()
			return nil, "", errors.New("种子文件无效")
		}
		hash = info.HashInfoBytes().String()
		if existing, ok := e.torrents[hash]; ok {
			handle = existing
		} else {
			handle, err = e.client.AddTorrent(info)
			if err != nil {
				e.mu.Unlock()
				return nil, "", fmt.Errorf("添加种子失败：%w", err)
			}
			handle.AddTrackers(e.resolvedTrackerTiers())
			e.torrents[hash] = handle
		}
	} else {
		address, normalized, err := normalizeBTAddress(source.Address)
		if err != nil {
			if source.Hash == "" {
				e.mu.Unlock()
				return nil, "", err
			}
			address = btMagnetPrefix + strings.ToLower(strings.TrimSpace(source.Hash))
			normalized = strings.ToLower(strings.TrimSpace(source.Hash))
		}
		hash = normalized
		if existing, ok := e.torrents[hash]; ok {
			handle = existing
		} else {
			handle, err = e.client.AddMagnet(address)
			if err != nil {
				e.mu.Unlock()
				return nil, "", fmt.Errorf("添加磁力任务失败：%w", err)
			}
			handle.AddTrackers(e.resolvedTrackerTiers())
			e.torrents[hash] = handle
		}
	}
	e.mu.Unlock()
	if handle.Info() != nil {
		return &nativeBTTorrent{t: handle, hash: hash}, hash, nil
	}
	timer := time.NewTimer(btResolveTimeout)
	defer timer.Stop()
	for {
		select {
		case <-handle.GotInfo():
			return &nativeBTTorrent{t: handle, hash: hash}, hash, nil
		case <-ctx.Done():
			return nil, hash, errors.New("获取种子信息超时，请检查磁力链接或网络")
		case <-timer.C:
			stats := handle.Stats()
			// 已经有 peer / 半开连接说明网络仍在推进，给一次宽限而不是直接判失败。
			if allowExtend && (stats.TotalPeers > 0 || stats.ActivePeers > 0 || stats.HalfOpenPeers > 0) {
				timer.Reset(btResolveExtend)
				allowExtend = false
				continue
			}
			return nil, hash, errors.New("获取种子信息超时，请检查磁力链接或网络")
		}
	}
}

type btResolveCounts struct {
	totalPeers    int
	activePeers   int
	halfOpenPeers int
	seeders       int
}

func (e *nativeBTEngine) resolveStats(hash string) btResolveCounts {
	e.mu.Lock()
	handle := e.torrents[hash]
	e.mu.Unlock()
	if handle == nil {
		return btResolveCounts{}
	}
	stats := handle.Stats()
	return btResolveCounts{
		totalPeers:    stats.TotalPeers,
		activePeers:   stats.ActivePeers,
		halfOpenPeers: stats.HalfOpenPeers,
		seeders:       stats.ConnectedSeeders,
	}
}

func (e *nativeBTEngine) recordMessage(event, level, message string) {
	if e.record == nil {
		return
	}
	e.record(diagnosticEvent{
		Time:    time.Now(),
		Level:   level,
		Event:   event,
		Message: message,
	})
}

func (e *nativeBTEngine) logResolve(event, level, hash string, started time.Time, handle btTorrent, resolveErr error) {
	if e.record == nil {
		return
	}
	counts := btResolveCounts{}
	if handle != nil {
		stats := handle.(*nativeBTTorrent).t.Stats()
		counts.totalPeers = stats.TotalPeers
		counts.activePeers = stats.ActivePeers
		counts.halfOpenPeers = stats.HalfOpenPeers
		counts.seeders = stats.ConnectedSeeders
	} else {
		counts = e.resolveStats(hash)
	}
	shortHash := hash
	if len(shortHash) > 8 {
		shortHash = shortHash[:8]
	}
	proxyState := "off"
	if e.proxyEnabled {
		proxyState = "on"
	}
	message := fmt.Sprintf("hash=%s elapsed=%dms peers=%d active=%d halfopen=%d seeders=%d proxy=%s",
		shortHash, time.Since(started).Milliseconds(), counts.totalPeers, counts.activePeers,
		counts.halfOpenPeers, counts.seeders, proxyState)
	if resolveErr != nil {
		message += " result=timeout"
	} else {
		message += " result=ok"
	}
	e.recordMessage(event, level, message)
}

// rebuildClient 在 DHT socket 静默失效（0 peer 超时）时重建底层 BT 客户端，
// 重新打开 UDP socket 与 DHT 引导，不影响对外持有的 btEngine 引用。
func (e *nativeBTEngine) rebuildClient() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	fresh, err := newNativeBTEngineWithTrackers(e.dataDir, e.proxyURL, e.record, e.userTrackers)
	if err != nil {
		return err
	}
	updated := fresh.(*nativeBTEngine)
	for _, handle := range e.torrents {
		handle.Drop()
	}
	oldClient, oldStorage := e.client, e.storage
	e.client, e.storage, e.torrents = updated.client, updated.storage, map[string]*torrent.Torrent{}
	if oldClient != nil {
		_ = oldClient.Close()
	}
	if oldStorage != nil {
		_ = oldStorage.Close()
	}
	return nil
}

func (e *nativeBTEngine) Status(hash string) (map[string]any, bool) {
	hash = strings.ToLower(strings.TrimSpace(hash))
	e.mu.Lock()
	handle, ok := e.torrents[hash]
	e.mu.Unlock()
	if !ok {
		return nil, false
	}
	return (&nativeBTTorrent{t: handle, hash: hash}).Status(), true
}

func (e *nativeBTEngine) Cancel(hash string) bool {
	hash = strings.ToLower(strings.TrimSpace(hash))
	e.mu.Lock()
	defer e.mu.Unlock()
	handle, ok := e.torrents[hash]
	if !ok {
		return false
	}
	handle.Drop()
	delete(e.torrents, hash)
	return true
}

func (e *nativeBTEngine) Close() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, handle := range e.torrents {
		handle.Drop()
	}
	e.torrents = map[string]*torrent.Torrent{}
	errs := e.client.Close()
	if e.storage != nil {
		errs = append(errs, e.storage.Close())
		e.storage = nil
	}
	return errors.Join(errs...)
}

func (h *nativeBTTorrent) InfoHash() string { return h.hash }

func (h *nativeBTTorrent) Name() string { return h.t.Name() }

func (h *nativeBTTorrent) Status() map[string]any {
	total := h.t.Length()
	completed := h.t.BytesCompleted()
	progress := 0.0
	if total > 0 {
		progress = float64(completed) / float64(total)
	}
	stats := h.t.Stats()
	return map[string]any{
		"hash":           h.hash,
		"name":           h.t.Name(),
		"progress":       progress,
		"bytesCompleted": completed,
		"totalLength":    total,
		"peers":          stats.TotalPeers,
		"activePeers":    stats.ActivePeers,
		"seeders":        stats.ConnectedSeeders,
	}
}

func (h *nativeBTTorrent) Files() []btFileInfo {
	files := h.t.Files()
	result := make([]btFileInfo, 0, len(files))
	for index, file := range files {
		result = append(result, btFileInfo{
			Index:  index,
			Name:   file.DisplayPath(),
			Length: file.Length(),
		})
	}
	return result
}

func (h *nativeBTTorrent) OpenReader(fileIndex int) (btFileReader, error) {
	files := h.t.Files()
	if fileIndex < 0 || fileIndex >= len(files) {
		return nil, errors.New("种子文件不存在")
	}
	file := files[fileIndex]
	if file.Length() <= 0 {
		return nil, errors.New("种子文件为空")
	}
	reader := file.NewReader()
	reader.SetResponsive()
	reader.SetReadahead(btDefaultReadahead)
	return reader, nil
}

func (h *nativeBTTorrent) Close() error { return nil }
