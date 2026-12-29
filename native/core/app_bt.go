package core

import (
	"context"
	"encoding/base32"
	"encoding/hex"
	"errors"
	"regexp"
	"strings"
)

const btMagnetPrefix = "magnet:?xt=urn:btih:"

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

type btTorrent interface {
	InfoHash() string
	Name() string
	Status() map[string]any
	Files() []btFileInfo
	ReadAt(fileIndex int, offset int64, buf []byte) (int, error)
	Close() error
}

type btEngine interface {
	Resolve(ctx context.Context, address string) (btTorrent, error)
	Status(hash string) (map[string]any, bool)
	Cancel(hash string) bool
	Close() error
}

func (d *Downloader) BTStatus(hash string) (map[string]any, bool) {
	if d == nil || d.bt == nil {
		return nil, false
	}
	return d.bt.Status(hash)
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
