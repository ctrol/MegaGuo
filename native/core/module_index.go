package core

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	moduleIndexFormat  = 1
	moduleIndexBytes   = 1 << 20
	moduleFetchTimeout = 10 * time.Second
	moduleIndexCache   = 7 * 24 * time.Hour
	moduleIndexFile    = "module-index-cache.json"
)

//go:embed all:module_data
var embeddedModuleIndexFS embed.FS

var (
	moduleIndexAddresses = []string{
		"https://raw.githubusercontent.com/ctrol/ModuleBase/main/GuoApp/index.json",
		"https://cdn.jsdelivr.net/gh/ctrol/ModuleBase@main/GuoApp/index.json",
		"https://fastly.jsdelivr.net/gh/ctrol/ModuleBase@main/GuoApp/index.json",
		"https://testingcf.jsdelivr.net/gh/ctrol/ModuleBase@main/GuoApp/index.json",
		"https://gh-proxy.org/https://raw.githubusercontent.com/ctrol/ModuleBase/main/GuoApp/index.json",
		"https://gh-proxy.com/https://raw.githubusercontent.com/ctrol/ModuleBase/main/GuoApp/index.json",
		"https://ghfast.top/https://raw.githubusercontent.com/ctrol/ModuleBase/main/GuoApp/index.json",
	}
	moduleFileAddresses = []string{
		"https://raw.githubusercontent.com/%s/%s/%s",
		"https://cdn.jsdelivr.net/gh/%s@%s/%s",
		"https://fastly.jsdelivr.net/gh/%s@%s/%s",
		"https://testingcf.jsdelivr.net/gh/%s@%s/%s",
		"https://gh-proxy.org/https://raw.githubusercontent.com/%s/%s/%s",
		"https://gh-proxy.com/https://raw.githubusercontent.com/%s/%s/%s",
		"https://ghfast.top/https://raw.githubusercontent.com/%s/%s/%s",
	}
	moduleIndexRepo = regexp.MustCompile(`^[A-Za-z0-9-]+/[A-Za-z0-9._-]+$`)
	moduleIndexTag  = regexp.MustCompile(`^(v\d+\.\d+\.\d+|main)$`)
	moduleIndexPath = regexp.MustCompile(`^[A-Za-z0-9._/-]+$`)
	moduleIndexHash = regexp.MustCompile(`^[0-9a-f]{64}$`)
	moduleIndexRef  = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

type moduleIndexEntry struct {
	ID          string            `json:"id"`
	Name        string            `json:"name"`
	Version     string            `json:"version"`
	Description string            `json:"description"`
	API         int               `json:"api"`
	Adult       bool              `json:"adult"`
	Repo        string            `json:"repo"`
	Tag         string            `json:"tag"`
	Path        string            `json:"path,omitempty"`
	Ref         string            `json:"ref,omitempty"`
	SHA256      map[string]string `json:"sha256"`
	Bundled     bool              `json:"bundled,omitempty"`
}

func (entry moduleIndexEntry) usable() bool {
	return entry.API >= moduleMinAPIVersion && entry.API <= moduleAPIVersion && moduleIDPattern.MatchString(entry.ID) && strings.TrimSpace(entry.Name) != "" &&
		moduleIndexRepo.MatchString(entry.Repo) && moduleIndexTag.MatchString(entry.Tag) &&
		(entry.Ref == "" || moduleIndexRef.MatchString(entry.Ref)) &&
		(entry.Path == "" || moduleIndexPath.MatchString(entry.Path) && !strings.Contains(entry.Path, "..")) &&
		moduleIndexHash.MatchString(entry.SHA256[moduleManifest]) && moduleIndexHash.MatchString(entry.SHA256[moduleEntry])
}

type moduleIndexCacheFile struct {
	At      time.Time          `json:"at"`
	Mirror  int                `json:"mirror"`
	Entries []moduleIndexEntry `json:"entries"`
}

func (engine *nativeEngine) rememberModuleIndex(entries []moduleIndexEntry, mirror int) {
	engine.indexCacheMu.Lock()
	defer engine.indexCacheMu.Unlock()
	now := time.Now()
	engine.indexCacheEntries = append([]moduleIndexEntry(nil), entries...)
	engine.indexCacheMirror = mirror
	engine.indexCacheAt = now
	if engine.cacheDirectory == "" {
		return
	}
	raw, err := json.Marshal(moduleIndexCacheFile{At: now, Mirror: mirror, Entries: entries})
	if err != nil {
		return
	}
	path := filepath.Join(engine.cacheDirectory, moduleIndexFile)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		return
	}
}

// 安装或更新模块时复用最近一次成功获取的索引，避免因为索引站点暂时不可达而误报模块缺失
func (engine *nativeEngine) cachedModuleIndex() ([]moduleIndexEntry, int, bool) {
	engine.indexCacheMu.Lock()
	entries, mirror, at := engine.indexCacheEntries, engine.indexCacheMirror, engine.indexCacheAt
	engine.indexCacheMu.Unlock()
	if len(entries) > 0 && time.Since(at) < moduleIndexCache {
		return entries, mirror, true
	}
	if engine.cacheDirectory == "" {
		return nil, 0, false
	}
	raw, err := os.ReadFile(filepath.Join(engine.cacheDirectory, moduleIndexFile))
	if err != nil {
		return nil, 0, false
	}
	var cached moduleIndexCacheFile
	if err := json.Unmarshal(raw, &cached); err != nil || len(cached.Entries) == 0 || time.Since(cached.At) >= moduleIndexCache {
		return nil, 0, false
	}
	engine.indexCacheMu.Lock()
	engine.indexCacheEntries = cached.Entries
	engine.indexCacheMirror = cached.Mirror
	engine.indexCacheAt = cached.At
	engine.indexCacheMu.Unlock()
	return cached.Entries, cached.Mirror, true
}

func localModuleIndex() ([]moduleIndexEntry, error) {
	raw, err := embeddedModuleIndexFS.ReadFile("module_data/index.json")
	if err != nil {
		return nil, err
	}
	return parseModuleIndex(raw)
}

func prefersIndexEntry(candidate, existing moduleIndexEntry) bool {
	if candidate.API != existing.API {
		return candidate.API > existing.API
	}
	return newerModuleVersion(candidate.Version, existing.Version)
}

func parseModuleIndex(raw []byte) ([]moduleIndexEntry, error) {
	var index struct {
		Format  int                `json:"format"`
		Modules []moduleIndexEntry `json:"modules"`
	}
	if err := json.Unmarshal(raw, &index); err != nil {
		return nil, errors.New("索引格式无效")
	}
	if index.Format != moduleIndexFormat {
		return nil, fmt.Errorf("索引格式为第 %d 版，请更新应用", index.Format)
	}
	entries := []moduleIndexEntry{}
	positions := map[string]int{}
	for _, entry := range index.Modules {
		if !entry.usable() {
			continue
		}
		if pos, exists := positions[entry.ID]; exists {
			if prefersIndexEntry(entry, entries[pos]) {
				entries[pos] = entry
			}
			continue
		}
		positions[entry.ID] = len(entries)
		entries = append(entries, entry)
	}
	return entries, nil
}

func (engine *nativeEngine) moduleIndex(ctx context.Context) ([]moduleIndexEntry, int, error) {
	count := len(moduleIndexAddresses)
	if count == 0 {
		return nil, 0, errors.New("读取模块索引失败：无可用镜像")
	}
	type mirrorResult struct {
		mirror  int
		entries []moduleIndexEntry
		err     error
	}
	raceCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	results := make(chan mirrorResult, count)
	stamp := time.Now().UnixNano()
	launch := func(idx int) {
		address := moduleIndexAddresses[idx]
		// 索引经由多个 CDN 分发，旧缓存可能缺少新上架的模块，加上时间戳强制取最新
		separator := "?"
		if strings.Contains(address, "?") {
			separator = "&"
		}
		address = fmt.Sprintf("%s%s_mg=%d", address, separator, stamp)
		go func() {
			raw, err := engine.fetchModuleResource(raceCtx, address, moduleIndexBytes)
			if err == nil {
				var entries []moduleIndexEntry
				if entries, err = parseModuleIndex(raw); err == nil {
					results <- mirrorResult{mirror: idx, entries: entries}
					return
				}
			}
			results <- mirrorResult{mirror: idx, err: err}
		}()
	}
	failures := make([]string, count)
	launched, completed := 0, 0
	launch(0)
	launched = 1
	timer := time.NewTimer(250 * time.Millisecond)
	defer timer.Stop()
	for completed < count {
		if launched < count {
			select {
			case out := <-results:
				completed++
				if out.err == nil {
					return out.entries, out.mirror, nil
				}
				failures[out.mirror] = out.err.Error()
				if completed == launched {
					launch(launched)
					launched++
					if !timer.Stop() {
						select {
						case <-timer.C:
						default:
						}
					}
					timer.Reset(250 * time.Millisecond)
				}
			case <-timer.C:
				launch(launched)
				launched++
				if launched < count {
					timer.Reset(250 * time.Millisecond)
				}
			case <-ctx.Done():
				return nil, 0, ctx.Err()
			}
		} else {
			select {
			case out := <-results:
				completed++
				if out.err == nil {
					return out.entries, out.mirror, nil
				}
				failures[out.mirror] = out.err.Error()
			case <-ctx.Done():
				return nil, 0, ctx.Err()
			}
		}
	}
	nonEmpty := failures[:0]
	for _, f := range failures {
		if f != "" {
			nonEmpty = append(nonEmpty, f)
		}
	}
	return nil, 0, fmt.Errorf("读取模块索引失败：%s", strings.Join(nonEmpty, "；"))
}

func (engine *nativeEngine) moduleStore(ctx context.Context) (map[string]any, error) {
	entries, mirror, err := engine.moduleIndex(ctx)
	bundled := bundledIndexEntries()
	if err == nil {
		engine.rememberModuleIndex(entries, mirror)
	} else if cached, _, ok := engine.cachedModuleIndex(); ok {
		entries = cached
	} else {
		local, localErr := localModuleIndex()
		if localErr == nil {
			bundledIDs := map[string]bool{}
			for _, item := range bundled {
				bundledIDs[item.ID] = true
			}
			entries = slices.DeleteFunc(local, func(item moduleIndexEntry) bool {
				return bundledIDs[item.ID]
			})
		}
	}
	if err != nil && len(bundled) == 0 && len(entries) == 0 {
		return nil, err
	}
	items := append(bundled, entries...)
	result := map[string]any{"items": items}
	if err != nil {
		result["warning"] = err.Error()
	}
	return result, nil
}

func (engine *nativeEngine) indexedModulePackage(ctx context.Context, id string, bundled bool) ([]byte, error) {
	if bundled {
		modules, _ := readBundledModules()
		if modules[id].raw == nil {
			return nil, fmt.Errorf("安装包没有内置 %s", id)
		}
		return zipModuleFiles(modules[id].raw, modules[id].code)
	}
	entries, mirror, indexErr := engine.moduleIndex(ctx)
	if indexErr == nil {
		engine.rememberModuleIndex(entries, mirror)
	} else if cached, cachedMirror, ok := engine.cachedModuleIndex(); ok {
		entries, mirror = cached, cachedMirror
	} else {
		local, localErr := localModuleIndex()
		if localErr != nil {
			return nil, indexErr
		}
		entries, mirror = local, 0
	}
	for _, entry := range entries {
		if entry.ID != id {
			continue
		}
		manifest, err := engine.fetchIndexedFile(ctx, entry, mirror, moduleManifest, moduleManifestBytes)
		if err != nil {
			return nil, err
		}
		code, err := engine.fetchIndexedFile(ctx, entry, mirror, moduleEntry, moduleEntryBytes)
		if err != nil {
			return nil, err
		}
		return zipModuleFiles(manifest, code)
	}
	if indexErr != nil {
		return nil, fmt.Errorf("暂时无法连接模块仓库，请检查网络后重试（%s）", indexErr.Error())
	}
	return nil, fmt.Errorf("模块索引里没有 %s", id)
}

// indexedFileRef 返回固定模块文件地址的引用：优先提交 SHA（内容不可变，CDN
// 分支缓存过期也不会导致校验失败），否则回退索引里的 tag。
func indexedFileRef(entry moduleIndexEntry) string {
	if entry.Ref != "" && moduleIndexRef.MatchString(entry.Ref) {
		return entry.Ref
	}
	return entry.Tag
}

func (engine *nativeEngine) fetchIndexedFile(ctx context.Context, entry moduleIndexEntry, mirror int, name string, limit int) ([]byte, error) {
	data, err := engine.tryFetchIndexedFile(ctx, entry, mirror, name, limit)
	if err == nil {
		return data, nil
	}
	// 多半是设备拿到的索引缓存落后于 CDN 文件缓存（或相反）。强制重取一次
	// 最新索引，按新索引再轮询全部镜像重试一轮。
	if fresh, freshMirror, freshErr := engine.moduleIndex(ctx); freshErr == nil {
		for _, candidate := range fresh {
			if candidate.ID != entry.ID {
				continue
			}
			engine.rememberModuleIndex(fresh, freshMirror)
			retryData, retryErr := engine.tryFetchIndexedFile(ctx, candidate, freshMirror, name, limit)
			if retryErr == nil {
				return retryData, nil
			}
			return nil, staleCacheError(retryErr, entry, name)
		}
	}
	return nil, staleCacheError(err, entry, name)
}

func staleCacheError(err error, entry moduleIndexEntry, name string) error {
	if strings.Contains(err.Error(), "文件校验不符") {
		return fmt.Errorf("下载 %s 的 %s 失败：镜像缓存尚未同步，请稍后重试（%s）", entry.Name, name, err)
	}
	return fmt.Errorf("下载 %s 的 %s 失败：%s", entry.Name, name, err)
}

func (engine *nativeEngine) tryFetchIndexedFile(ctx context.Context, entry moduleIndexEntry, mirror int, name string, limit int) ([]byte, error) {
	filePath := name
	if entry.Path != "" {
		filePath = strings.Trim(entry.Path, "/") + "/" + name
	}
	ref := indexedFileRef(entry)
	var failures []string
	for offset := range moduleFileAddresses {
		pattern := moduleFileAddresses[(mirror+offset)%len(moduleFileAddresses)]
		data, err := engine.fetchModuleResource(ctx, fmt.Sprintf(pattern, entry.Repo, ref, filePath), limit)
		if err == nil {
			sum := sha256.Sum256(data)
			if hex.EncodeToString(sum[:]) == entry.SHA256[name] {
				return data, nil
			}
			err = errors.New("文件校验不符")
		}
		failures = append(failures, err.Error())
	}
	return nil, fmt.Errorf("下载 %s 的 %s 失败：%s", entry.Name, name, strings.Join(failures, "；"))
}

func (engine *nativeEngine) fetchModuleResource(ctx context.Context, address string, limit int) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, moduleFetchTimeout)
	defer cancel()
	return engine.fetchLimited(ctx, address, limit)
}

func zipModuleFiles(manifest, code []byte) ([]byte, error) {
	var buffer bytes.Buffer
	archive := zip.NewWriter(&buffer)
	for _, file := range []struct {
		name string
		data []byte
	}{{moduleManifest, manifest}, {moduleEntry, code}} {
		writer, err := archive.Create(file.name)
		if err != nil {
			return nil, err
		}
		if _, err := writer.Write(file.data); err != nil {
			return nil, err
		}
	}
	if err := archive.Close(); err != nil {
		return nil, err
	}
	return buffer.Bytes(), nil
}
