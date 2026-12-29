package core

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const btStreamChunk = 256 << 10

func (stream *nativeStreamServer) nativeOpenBT(source, hash string, fileIndex int) (string, string) {
	address, token := stream.openEpisode(source, "", ProviderMedia{URL: btMagnetPrefix + hash})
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
			asset.contentType = "video/mp4"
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
	if len(parts) != 2 || parts[0] == "" {
		return 0, -1, false, errors.New("不支持的 Range 请求")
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
	if stream.downloader == nil || stream.downloader.bt == nil {
		http.Error(writer, "BT 引擎不可用", http.StatusNotImplemented)
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	handle, err := stream.downloader.bt.Resolve(ctx, asset.btHash)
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
	writer.Header().Set("Accept-Ranges", "bytes")
	writer.Header().Set("Content-Type", asset.contentType)
	writer.Header().Set("Content-Length", strconv.FormatInt(end-start+1, 10))
	if ranged {
		writer.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, size))
		writer.WriteHeader(http.StatusPartialContent)
	} else {
		writer.WriteHeader(http.StatusOK)
	}
	if request.Method == http.MethodHead {
		return
	}
	_ = http.NewResponseController(writer).SetWriteDeadline(time.Now().Add(5 * time.Minute))
	buffer := make([]byte, btStreamChunk)
	for offset := start; offset <= end; {
		if ctx.Err() != nil {
			return
		}
		want := int(min(int64(len(buffer)), end-offset+1))
		read, err := handle.ReadAt(asset.btFile, offset, buffer[:want])
		if read > 0 {
			if _, writeErr := writer.Write(buffer[:read]); writeErr != nil {
				return
			}
			offset += int64(read)
		}
		if err != nil || read == 0 {
			return
		}
	}
}

func (engine *nativeEngine) resolveBT(ctx context.Context, address string, fileIndex int) (map[string]any, error) {
	if engine.downloader == nil || engine.downloader.bt == nil {
		return nil, errBTUnsupported
	}
	magnet, hash, err := normalizeBTAddress(address)
	if err != nil {
		return nil, err
	}
	handle, err := engine.downloader.bt.Resolve(ctx, magnet)
	if err != nil {
		return nil, err
	}
	files := handle.Files()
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
	url, _ := stream.nativeOpenBT("bt:"+hash, hash, fileIndex)
	result["url"] = url
	result["fileIndex"] = fileIndex
	return result, nil
}
