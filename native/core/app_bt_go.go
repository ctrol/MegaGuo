package core

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/metainfo"
	"github.com/anacrolix/torrent/storage"
)

// 站源磁力往往只带 1 个 tracker，移动网络下 UDP/DHT 又容易受限；
// 给所有种子补充公共 tracker  tiers，显著加快找 peer 和首帧起播。
var btExtraTrackers = [][]string{
	{
		"udp://tracker.opentrackr.org:1337/announce",
		"udp://open.stealth.si:80/announce",
		"udp://tracker.torrent.eu.org:451/announce",
		"udp://tracker.moeking.me:6969/announce",
		"udp://tracker.btzoo.eu:80/announce",
		"udp://explodie.org:6969/announce",
		"udp://tracker.theoks.net:6969/announce",
		"udp://p4p.arenabg.com:1337/announce",
		"udp://open.demonii.com:1337/announce",
		"http://bttracker.debian.org:6969/announce",
	},
}

type nativeBTEngine struct {
	mu       sync.Mutex
	client   *torrent.Client
	storage  io.Closer
	torrents map[string]*torrent.Torrent
}

type nativeBTTorrent struct {
	t    *torrent.Torrent
	hash string
}

func newNativeBTEngine(dataDir string) (btEngine, error) {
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
	client, err := torrent.NewClient(config)
	if err != nil {
		_ = storageImpl.Close()
		return nil, err
	}
	return &nativeBTEngine{client: client, storage: storageImpl, torrents: map[string]*torrent.Torrent{}}, nil
}

func (e *nativeBTEngine) Resolve(ctx context.Context, source btSource) (btTorrent, error) {
	var (
		handle *torrent.Torrent
		hash   string
	)
	e.mu.Lock()
	if len(source.Torrent) > 0 {
		info, err := metainfo.Load(bytes.NewReader(source.Torrent))
		if err != nil {
			e.mu.Unlock()
			return nil, errors.New("种子文件无效")
		}
		hash = info.HashInfoBytes().String()
		if existing, ok := e.torrents[hash]; ok {
			handle = existing
		} else {
			handle, err = e.client.AddTorrent(info)
			if err != nil {
				e.mu.Unlock()
				return nil, fmt.Errorf("添加种子失败：%w", err)
			}
			handle.AddTrackers(btExtraTrackers)
			e.torrents[hash] = handle
		}
	} else {
		address, normalized, err := normalizeBTAddress(source.Address)
		if err != nil {
			if source.Hash == "" {
				e.mu.Unlock()
				return nil, err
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
				return nil, fmt.Errorf("添加磁力任务失败：%w", err)
			}
			handle.AddTrackers(btExtraTrackers)
			e.torrents[hash] = handle
		}
	}
	e.mu.Unlock()
	if handle.Info() == nil {
		select {
		case <-handle.GotInfo():
		case <-ctx.Done():
			return nil, errors.New("获取种子信息超时，请检查磁力链接或网络")
		}
	}
	return &nativeBTTorrent{t: handle, hash: hash}, nil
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
