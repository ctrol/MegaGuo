package core

import (
	"context"
	"encoding/base32"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"strings"
)

const (
	btMagnetPrefix    = "magnet:?xt=urn:btih:"
	btTorrentMaxBytes = 16 << 20
	btStreamChunk     = 256 << 10
	// 预读 32MB 会要求先下完 32MB 的 piece 才顺畅起播；配合响应式读取 16MB
	// 既能秒开，又给 piece 调度器足够跑道并行连接多个 peer 吸收速度波动。
	btDefaultReadahead = 16 << 20
)

var (
	btHashPattern    = regexp.MustCompile(`(?i)^[0-9a-f]{40}$`)
	btBase32Pattern  = regexp.MustCompile(`(?i)^[a-z2-7]{32}$`)
	errBTUnsupported = errors.New("当前平台不支持 BT 引擎")
)

type btFileInfo struct {
	Index  int    `json:"index"`
	Name   string `json:"name"`
	Length int64  `json:"length"`
}

type btFileReader interface {
	io.ReadSeekCloser
	SetContext(context.Context)
	SetReadahead(int64)
	SetResponsive()
}

type btSource struct {
	Address   string
	Hash      string
	Torrent   []byte
	FileIndex int
}

type btTorrent interface {
	InfoHash() string
	Name() string
	Status() map[string]any
	Files() []btFileInfo
	OpenReader(fileIndex int) (btFileReader, error)
	Close() error
}

type btEngine interface {
	Resolve(ctx context.Context, source btSource) (btTorrent, error)
	Status(hash string) (map[string]any, bool)
	Cancel(hash string) bool
	SetExtraTrackers(tiers [][]string)
	Close() error
}

// loadedBT 返回已创建的 BT 引擎；未使用过 BT 时返回 nil，不触发初始化。
func (d *Downloader) loadedBT() btEngine {
	if d == nil {
		return nil
	}
	d.btMu.Lock()
	defer d.btMu.Unlock()
	return d.bt
}

// btClient 首次用到 BT 时再创建引擎并监听本地端口，避免应用启动即初始化
// BT 存储与网络组件。
func (d *Downloader) btClient() (btEngine, error) {
	if d == nil {
		return nil, errBTUnsupported
	}
	d.btMu.Lock()
	defer d.btMu.Unlock()
	if d.bt != nil {
		return d.bt, nil
	}
	if d.cfg.cacheDir == "" {
		return nil, errBTUnsupported
	}
	client, err := newNativeBTEngineWithTrackers(
		d.cfg.cacheDir,
		d.proxyRouter.btProxy(),
		d.recordDiagnostic,
		btUserTrackerTiers(d.btUserTrackers),
	)
	if err != nil {
		return nil, err
	}
	d.bt = client
	return client, nil
}

func (d *Downloader) BTStatus(hash string) (map[string]any, bool) {
	client := d.loadedBT()
	if client == nil {
		return nil, false
	}
	return client.Status(hash)
}

func (media ProviderMedia) hasBT() bool {
	return strings.TrimSpace(media.Magnet) != "" || strings.TrimSpace(media.InfoHash) != "" || strings.TrimSpace(media.TorrentURL) != ""
}

func (media ProviderMedia) btAddress() (string, string, bool, error) {
	magnet := strings.TrimSpace(media.Magnet)
	infoHash := strings.TrimSpace(media.InfoHash)
	if magnet == "" && infoHash == "" {
		return "", "", strings.TrimSpace(media.TorrentURL) != "", nil
	}
	raw := magnet
	if raw == "" {
		raw = infoHash
	}
	address, hash, err := normalizeBTAddress(raw)
	if err != nil {
		return "", "", true, err
	}
	if magnet != "" && infoHash != "" {
		if _, extra, err := normalizeBTAddress(infoHash); err != nil || extra != hash {
			return "", "", true, errors.New("磁力地址与 infoHash 不一致")
		}
	}
	return address, hash, true, nil
}

func normalizeBTAddress(raw string) (string, string, error) {
	address := strings.TrimSpace(raw)
	switch {
	case strings.HasPrefix(strings.ToLower(address), btMagnetPrefix):
		payload := address[len(btMagnetPrefix):]
		end := strings.IndexAny(payload, "&")
		if end >= 0 {
			payload = payload[:end]
		}
		hash, err := normalizeBTHash(payload)
		if err != nil {
			return "", "", err
		}
		return address, hash, nil
	default:
		hash, err := normalizeBTHash(address)
		if err != nil {
			return "", "", err
		}
		return btMagnetPrefix + hash, hash, nil
	}
}

func normalizeBTHash(raw string) (string, error) {
	value := strings.TrimSpace(raw)
	if btHashPattern.MatchString(value) {
		return strings.ToLower(value), nil
	}
	if btBase32Pattern.MatchString(value) {
		decoded, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(strings.ToUpper(value))
		if err == nil && len(decoded) == 20 {
			return hex.EncodeToString(decoded), nil
		}
	}
	return "", errors.New("磁力地址或 infoHash 无效")
}

func (engine *nativeEngine) prepareBTSource(ctx context.Context, media ProviderMedia) (btSource, error) {
	address, hash, isBT, err := media.btAddress()
	if err != nil {
		return btSource{}, err
	}
	if !isBT {
		return btSource{}, errors.New("站源未返回磁力地址或种子")
	}
	source := btSource{Address: address, Hash: hash, FileIndex: media.FileIndex}
	if hash == "" && strings.TrimSpace(media.TorrentURL) != "" {
		raw, err := engine.fetchLimited(ctx, strings.TrimSpace(media.TorrentURL), btTorrentMaxBytes)
		if err != nil {
			return btSource{}, fmt.Errorf("下载种子失败：%w", err)
		}
		source.Torrent = raw
	}
	return source, nil
}

var btVideoExtensions = map[string]bool{
	".mp4": true, ".m4v": true, ".mkv": true, ".avi": true, ".mov": true,
	".ts": true, ".m2ts": true, ".webm": true, ".flv": true, ".wmv": true,
	".mpg": true, ".mpeg": true,
}

func selectBTFile(files []btFileInfo, requested int) (int, error) {
	if len(files) == 0 {
		return 0, errors.New("种子没有文件")
	}
	if requested >= 0 {
		if requested >= len(files) {
			return 0, errors.New("种子文件序号超出范围")
		}
		if files[requested].Length <= 0 {
			return 0, errors.New("种子文件为空")
		}
		return requested, nil
	}
	best := -1
	for index, file := range files {
		if file.Length <= 0 {
			continue
		}
		if btVideoExtensions[strings.ToLower(path.Ext(file.Name))] && (best < 0 || file.Length > files[best].Length) {
			best = index
		}
	}
	if best < 0 {
		for index, file := range files {
			if file.Length > 0 && (best < 0 || file.Length > files[best].Length) {
				best = index
			}
		}
	}
	if best < 0 {
		return 0, errors.New("种子没有可播放的文件")
	}
	return best, nil
}

func btContentType(name string) string {
	switch strings.ToLower(path.Ext(name)) {
	case ".webm":
		return "video/webm"
	case ".mkv":
		return "video/x-matroska"
	case ".mov":
		return "video/quicktime"
	case ".avi":
		return "video/x-msvideo"
	case ".ts", ".m2ts":
		return "video/mp2t"
	case ".flv":
		return "video/x-flv"
	case ".wmv":
		return "video/x-ms-wmv"
	default:
		return "video/mp4"
	}
}
