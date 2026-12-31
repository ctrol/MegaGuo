package core

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const btResolveTimeout = 45 * time.Second

func (stream *nativeStreamServer) nativeOpenBT(source, hash string, fileIndex int, fileName string) (string, string) {
	address, token := stream.openEpisode(source, "", ProviderMedia{URL: btMagnetPrefix + hash})
	contentType := btContentType(fileName)
	stream.mu.Lock()
	session := stream.sessions[token]
	stream.mu.Unlock()
	if session != nil {
		session.mu.Lock()
		for key, asset := range session.assets {
			asset.kind = "bt"
			asset.address = ""
			asset.btHash = hash
			asset.btFile = fileIndex
			asset.contentType = contentType
			asset.data = nil
			session.assets[key] = asset
		}
		session.mu.Unlock()
	}
	return address, token
}

func parseBTRange(header string, size int64) (int64, int64, bool, error) {
	if size <= 0 {
		return 0, -1, false, errors.New("种子文件长度无效")
	}
	if header == "" {
		return 0, size - 1, false, nil
	}
	if !strings.HasPrefix(header, "bytes=") || strings.Contains(header, ",") {
		return 0, -1, false, errors.New("不支持的 Range 请求")
	}
	parts := strings.SplitN(strings.TrimPrefix(header, "bytes="), "-", 2)
	if len(parts) != 2 {
		return 0, -1, false, errors.New("不支持的 Range 请求")
	}
	if parts[0] == "" {
		suffix, err := strconv.ParseInt(parts[1], 10, 64)
		if err != nil || suffix <= 0 {
			return 0, -1, false, errors.New("Range 无效")
		}
		if suffix > size {
			suffix = size
		}
		return size - suffix, size - 1, true, nil
	}
	start, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || start < 0 || start >= size {
		return 0, -1, false, errors.New("Range 超出文件范围")
	}
	end := size - 1
	if parts[1] != "" {
		end, err = strconv.ParseInt(parts[1], 10, 64)
		if err != nil || end < start {
			return 0, -1, false, errors.New("Range 无效")
		}
		if end >= size {
			end = size - 1
		}
	}
	return start, end, true, nil
}

func (stream *nativeStreamServer) nativeServeBT(ctx context.Context, writer http.ResponseWriter, request *http.Request, asset nativeStreamAsset) {
	if stream.downloader == nil {
		http.Error(writer, "BT 引擎不可用", http.StatusNotImplemented)
		return
	}
	client, err := stream.downloader.btClient()
	if err != nil {
		http.Error(writer, "BT 引擎不可用", http.StatusNotImplemented)
		return
	}
	resolveCtx, cancel := context.WithTimeout(ctx, btResolveTimeout)
	handle, err := client.Resolve(resolveCtx, btSource{Address: btMagnetPrefix + asset.btHash, Hash: asset.btHash, FileIndex: asset.btFile})
	cancel()
	if err != nil {
		http.Error(writer, err.Error(), http.StatusBadGateway)
		return
	}
	files := handle.Files()
	if asset.btFile < 0 || asset.btFile >= len(files) {
		http.NotFound(writer, request)
		return
	}
	size := files[asset.btFile].Length
	start, end, ranged, err := parseBTRange(request.Header.Get("Range"), size)
	if err != nil {
		writer.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", size))
		http.Error(writer, err.Error(), http.StatusRequestedRangeNotSatisfiable)
		return
	}
	if request.Method != http.MethodHead {
		reader, err := handle.OpenReader(asset.btFile)
		if err != nil {
			http.Error(writer, err.Error(), http.StatusBadGateway)
			return
		}
		defer reader.Close()
		reader.SetContext(ctx)
		reader.SetReadahead(btDefaultReadahead)
		reader.SetResponsive()
		if _, err := reader.Seek(start, io.SeekStart); err != nil {
			http.Error(writer, err.Error(), http.StatusBadGateway)
			return
		}
		writer.Header().Set("Accept-Ranges", "bytes")
		writer.Header().Set("Content-Type", asset.contentType)
		writer.Header().Set("Content-Length", strconv.FormatInt(end-start+1, 10))
		if ranged {
			writer.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, size))
			writer.WriteHeader(http.StatusPartialContent)
		} else {
			writer.WriteHeader(http.StatusOK)
		}
		_ = http.NewResponseController(writer).Flush()
		buffer := make([]byte, btStreamChunk)
		remaining := end - start + 1
		for remaining > 0 {
			if ctx.Err() != nil {
				return
			}
			want := int(min(int64(len(buffer)), remaining))
			read, readErr := reader.Read(buffer[:want])
			if read > 0 {
				if _, writeErr := writer.Write(buffer[:read]); writeErr != nil {
					return
				}
				remaining -= int64(read)
			}
			if readErr != nil {
				return
			}
			if read == 0 {
				return
			}
		}
		return
	}
	writer.Header().Set("Accept-Ranges", "bytes")
	writer.Header().Set("Content-Type", asset.contentType)
	writer.Header().Set("Content-Length", strconv.FormatInt(end-start+1, 10))
	if ranged {
		writer.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, size))
		writer.WriteHeader(http.StatusPartialContent)
	} else {
		writer.WriteHeader(http.StatusOK)
	}
}

func (engine *nativeEngine) nativeOpenBTPlayback(ctx context.Context, choice nativePlaybackChoice, media ProviderMedia) (nativePlan, error) {
	if engine.downloader == nil {
		return nativePlan{}, errBTUnsupported
	}
	client, err := engine.downloader.btClient()
	if err != nil {
		return nativePlan{}, err
	}
	source, err := engine.prepareBTSource(ctx, media)
	if err != nil {
		return nativePlan{}, err
	}
	resolveCtx, cancel := context.WithTimeout(ctx, btResolveTimeout)
	handle, err := client.Resolve(resolveCtx, source)
	cancel()
	if err != nil {
		return nativePlan{}, err
	}
	files := handle.Files()
	fileIndex, err := selectBTFile(files, media.FileIndex)
	if err != nil {
		return nativePlan{}, err
	}
	stream, err := engine.streamServer()
	if err != nil {
		return nativePlan{}, err
	}
	if err := stream.ensureLoopback(ctx); err != nil {
		return nativePlan{}, err
	}
	tokenBytes := make([]byte, 24)
	if _, err := rand.Read(tokenBytes); err != nil {
		return nativePlan{}, errors.New("无法初始化播放会话")
	}
	url, streamSession := stream.nativeOpenBT(choice.source, handle.InfoHash(), fileIndex, files[fileIndex].Name)
	plan := nativePlan{
		URL: url, Headers: map[string]string{}, Quality: media.Quality, Qualities: choice.qualities,
		RouteIndex: choice.index, RouteCount: len(choice.media), Session: hex.EncodeToString(tokenBytes),
	}
	choice.streamSession = streamSession
	choice.created = time.Now()
	engine.registerPlayback(plan.Session, choice, stream)
	return plan, nil
}

func (engine *nativeEngine) btSourceFromAddress(ctx context.Context, address string, fileIndex int) (btSource, error) {
	trimmed := strings.TrimSpace(address)
	lower := strings.ToLower(trimmed)
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		raw, err := engine.fetchLimited(ctx, trimmed, btTorrentMaxBytes)
		if err != nil {
			return btSource{}, fmt.Errorf("下载种子失败：%w", err)
		}
		return btSource{Torrent: raw, FileIndex: fileIndex}, nil
	}
	magnet, hash, err := normalizeBTAddress(trimmed)
	if err != nil {
		return btSource{}, err
	}
	return btSource{Address: magnet, Hash: hash, FileIndex: fileIndex}, nil
}

func (engine *nativeEngine) resolveBT(ctx context.Context, address string, fileIndex int) (map[string]any, error) {
	if engine.downloader == nil {
		return nil, errBTUnsupported
	}
	client, err := engine.downloader.btClient()
	if err != nil {
		return nil, err
	}
	source, err := engine.btSourceFromAddress(ctx, address, fileIndex)
	if err != nil {
		return nil, err
	}
	handle, err := client.Resolve(ctx, source)
	if err != nil {
		return nil, err
	}
	files := handle.Files()
	hash := handle.InfoHash()
	result := map[string]any{
		"hash":   hash,
		"name":   handle.Name(),
		"files":  files,
		"status": handle.Status(),
	}
	if fileIndex < 0 || fileIndex >= len(files) {
		return result, nil
	}
	stream, err := engine.streamServer()
	if err != nil {
		return nil, err
	}
	url, _ := stream.nativeOpenBT("bt:"+hash, hash, fileIndex, files[fileIndex].Name)
	result["url"] = url
	result["fileIndex"] = fileIndex
	return result, nil
}
