//go:build !ios

package core

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"sync"

	"github.com/anacrolix/torrent"
)

type nativeBTEngine struct {
	mu       sync.Mutex
	client   *torrent.Client
	torrents map[string]*torrent.Torrent
}

type nativeBTTorrent struct {
	t    *torrent.Torrent
	hash string
}

func newNativeBTEngine(dataDir string) (btEngine, error) {
	config := torrent.NewDefaultClientConfig()
	config.DataDir = filepath.Join(dataDir, "bt")
	config.ListenPort = 0
	client, err := torrent.NewClient(config)
	if err != nil {
		return nil, err
	}
	return &nativeBTEngine{client: client, torrents: map[string]*torrent.Torrent{}}, nil
}

func (e *nativeBTEngine) Resolve(ctx context.Context, address string) (btTorrent, error) {
	magnet, hash, err := normalizeBTAddress(address)
	if err != nil {
		return nil, err
	}
	e.mu.Lock()
	handle, exists := e.torrents[hash]
	if !exists {
		handle, err = e.client.AddMagnet(magnet)
		if err != nil {
			e.mu.Unlock()
			return nil, err
		}
		e.torrents[hash] = handle
	}
	e.mu.Unlock()
	if handle.Info() == nil {
		select {
		case <-handle.GotInfo():
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return &nativeBTTorrent{t: handle, hash: hash}, nil
}

func (e *nativeBTEngine) Status(hash string) (map[string]any, bool) {
	e.mu.Lock()
	handle, ok := e.torrents[hash]
	e.mu.Unlock()
	if !ok {
		return nil, false
	}
	return (&nativeBTTorrent{t: handle, hash: hash}).Status(), true
}

func (e *nativeBTEngine) Cancel(hash string) bool {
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
	return errors.Join(e.client.Close()...)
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

func (h *nativeBTTorrent) ReadAt(fileIndex int, offset int64, buf []byte) (int, error) {
	files := h.t.Files()
	if fileIndex < 0 || fileIndex >= len(files) {
		return 0, io.EOF
	}
	file := files[fileIndex]
	if offset < 0 || offset >= file.Length() {
		return 0, io.EOF
	}
	file.Download()
	reader := file.NewReader()
	defer reader.Close()
	reader.SetResponsive()
	if _, err := reader.Seek(offset, io.SeekStart); err != nil {
		return 0, err
	}
	total := 0
	for total < len(buf) {
		n, err := reader.Read(buf[total:])
		total += n
		if err != nil {
			if err == io.EOF && total > 0 {
				return total, nil
			}
			return total, err
		}
		if n == 0 {
			return total, io.EOF
		}
	}
	return total, nil
}

func (h *nativeBTTorrent) Close() error { return nil }
