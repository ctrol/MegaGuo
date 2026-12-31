package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"
)

const btDownloadInactivity = 90 * time.Second

type btProgressWriter struct {
	io.Writer
	manager    *nativeDownloads
	jobID      string
	written    int64
	total      int64
	lastReport time.Time
	onWrite    func()
}

func (w *btProgressWriter) Write(p []byte) (int, error) {
	n, err := w.Writer.Write(p)
	if n > 0 {
		w.written += int64(n)
		if w.onWrite != nil {
			w.onWrite()
		}
		now := time.Now()
		progress := 0.0
		if w.total > 0 {
			progress = min(1, float64(w.written)/float64(w.total))
		}
		if now.Sub(w.lastReport) >= 150*time.Millisecond || progress >= 1 {
			w.lastReport = now
			w.manager.progress(w.jobID, w.written, w.total, progress)
		}
	}
	return n, err
}

func safeBTDownloadName(raw string, index int) string {
	name := strings.TrimSpace(path.Base(strings.ReplaceAll(raw, "\\", "/")))
	name = strings.Map(func(r rune) rune {
		if r == '/' || r == '\\' || r == ':' || r == 0 || unicode.IsControl(r) {
			return '_'
		}
		return r
	}, name)
	for strings.HasPrefix(name, ".") {
		name = strings.TrimPrefix(name, ".")
	}
	if name == "" || name == "." || name == ".." {
		return "bt-" + strconv.Itoa(index) + ".bin"
	}
	const maxLen = 120
	if len(name) > maxLen {
		ext := path.Ext(name)
		if len(ext) > 16 {
			ext = ""
		}
		name = strings.TrimSpace(name[:maxLen-len(ext)]) + ext
	}
	return name
}

// transferBT 通过 BT 引擎将种子中的目标文件完整下载到任务目录，
// 之后复用下载队列的转换与本地播放流程。
func (manager *nativeDownloads) transferBT(ctx context.Context, job nativeDownloadJob, media ProviderMedia) (nativeDownloadResult, error) {
	engine := manager.engine
	if engine == nil || engine.downloader == nil {
		return nativeDownloadResult{}, errBTUnsupported
	}
	client, err := engine.downloader.btClient()
	if err != nil {
		return nativeDownloadResult{}, err
	}
	source, err := engine.prepareBTSource(ctx, media)
	if err != nil {
		return nativeDownloadResult{}, err
	}
	resolveCtx, cancelResolve := context.WithTimeout(ctx, btResolveTimeout)
	handle, err := client.Resolve(resolveCtx, source)
	cancelResolve()
	if err != nil {
		return nativeDownloadResult{}, err
	}
	manager.mu.Lock()
	if manager.swarmHashes == nil {
		manager.swarmHashes = map[string]string{}
	}
	if hash := handle.InfoHash(); hash != "" {
		manager.swarmHashes[job.ID] = hash
	}
	manager.mu.Unlock()
	files := handle.Files()
	fileIndex, err := selectBTFile(files, media.FileIndex)
	if err != nil {
		return nativeDownloadResult{}, err
	}
	file := files[fileIndex]
	entry := safeBTDownloadName(file.Name, fileIndex)
	directory := manager.jobDirectory(job)

	hasher := sha256.New()
	_, _ = io.WriteString(hasher, "bt\x00")
	_, _ = io.WriteString(hasher, source.Hash)
	_, _ = io.WriteString(hasher, "\x00")
	_, _ = io.WriteString(hasher, strconv.Itoa(fileIndex))
	_, _ = io.WriteString(hasher, "\x00")
	_, _ = io.WriteString(hasher, entry)
	_, _ = io.WriteString(hasher, "\x00")
	_, _ = io.WriteString(hasher, strconv.FormatInt(file.Length, 10))
	fingerprint := hex.EncodeToString(hasher.Sum(nil))
	marker := filepath.Join(directory, ".bundle")
	previous, _ := os.ReadFile(marker)
	if len(previous) > 0 && string(previous) != fingerprint {
		if err := os.RemoveAll(directory); err != nil {
			return nativeDownloadResult{}, errors.New("无法替换旧的下载文件")
		}
	}
	if err := os.MkdirAll(directory, 0700); err != nil {
		return nativeDownloadResult{}, errors.New("无法创建下载文件，请检查存储空间")
	}
	target := filepath.Join(directory, entry)
	if info, err := os.Stat(target); err == nil && info.Mode().IsRegular() &&
		file.Length > 0 && info.Size() == file.Length && string(previous) == fingerprint {
		manager.progress(job.ID, file.Length, file.Length, 1)
		return nativeDownloadResult{file: entry, quality: media.Quality}, nil
	}
	if err := nativeDownloadWrite(marker, []byte(fingerprint)); err != nil {
		return nativeDownloadResult{}, err
	}
	reader, err := handle.OpenReader(fileIndex)
	if err != nil {
		return nativeDownloadResult{}, err
	}
	defer reader.Close()

	readCtx, cancelRead := context.WithCancel(ctx)
	defer cancelRead()
	reader.SetContext(readCtx)
	reader.SetReadahead(btDefaultReadahead)

	output, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		return nativeDownloadResult{}, errors.New("无法创建下载文件，请检查存储空间")
	}
	inactivity := time.AfterFunc(btDownloadInactivity, cancelRead)
	writer := &btProgressWriter{
		Writer:  output,
		manager: manager,
		jobID:   job.ID,
		total:   file.Length,
		onWrite: func() { inactivity.Reset(btDownloadInactivity) },
	}
	_, copyErr := io.CopyBuffer(writer, reader, make([]byte, 256<<10))
	inactivity.Stop()
	closeErr := output.Close()
	if copyErr != nil {
		_ = os.Remove(target)
		if ctx.Err() != nil {
			return nativeDownloadResult{}, ctx.Err()
		}
		if readCtx.Err() != nil {
			return nativeDownloadResult{}, fmt.Errorf("BT 下载 %d 秒没有收到数据，请检查网络或换其他种子", int(btDownloadInactivity.Seconds()))
		}
		return nativeDownloadResult{}, fmt.Errorf("BT 下载失败：%w", PublicError(copyErr))
	}
	if closeErr != nil {
		return nativeDownloadResult{}, closeErr
	}
	if ctx.Err() != nil {
		return nativeDownloadResult{}, ctx.Err()
	}
	if file.Length > 0 && writer.written != file.Length {
		return nativeDownloadResult{}, errors.New("BT 下载文件不完整，请重试")
	}
	manager.progress(job.ID, writer.written, file.Length, 1)
	return nativeDownloadResult{file: entry, quality: media.Quality}, nil
}
