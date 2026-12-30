package core

import (
	"context"
	"strings"
	"testing"
)

func TestModuleTorrentCapability(t *testing.T) {
	const hash = "0123456789abcdef0123456789abcdef01234567"
	manifest := `{"id":"btmod","name":"磁力测试","runtime":"js","api":3,"version":"1.0.0","adult":false,"hosts":["example.com"],"capabilities":["torrent"]}`
	code := `
module.exports = {
  categories() { return [{ id: "all", name: "全部" }]; },
  catalogPage() { return { items: [], hasMore: false }; },
  detail() { return { drama: { id: host.dramaId("x"), title: "x" }, chapters: [] }; },
  resolveMedia() { return { magnet: "magnet:?xt=urn:btih:` + hash + `", fileIndex: 3 }; },
};`
	module, err := readModule(writeTestModule(t, manifest, code))
	if err != nil {
		t.Fatal(err)
	}
	provider := module.provider(&moduleTestHost{})
	torrentProvider, ok := providerAs[TorrentProvider](provider)
	if !ok || !torrentProvider.TorrentCapability() {
		t.Fatal("torrent capability missing")
	}
	media, err := provider.ResolveMedia(context.Background(), Task{})
	if err != nil {
		t.Fatal(err)
	}
	if !media.hasBT() || media.FileIndex != 3 || media.Magnet != "magnet:?xt=urn:btih:"+hash {
		t.Fatalf("media = %+v", media)
	}

	if _, err := parseModule([]byte(`{"id":"oldbt","name":"旧版","runtime":"js","api":2,"version":"1.0.0","adult":false,"capabilities":["torrent"]}`), []byte("")); err == nil || !strings.Contains(err.Error(), "api") {
		t.Fatalf("api 2 torrent capability should be rejected, got %v", err)
	}

	unclaimed := strings.Replace(manifest, `"capabilities":["torrent"]`, `"capabilities":[]`, 1)
	module, err = readModule(writeTestModule(t, unclaimed, code))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := module.provider(&moduleTestHost{}).ResolveMedia(context.Background(), Task{}); err == nil || !strings.Contains(err.Error(), "torrent") {
		t.Fatalf("undeclared torrent media should be rejected, got %v", err)
	}

	urlCode := strings.Replace(code, `resolveMedia() { return { magnet: "magnet:?xt=urn:btih:`+hash+`", fileIndex: 3 }; }`, `resolveMedia() { return { torrentUrl: "https://example.com/a.torrent" }; }`, 1)
	module, err = readModule(writeTestModule(t, manifest, urlCode))
	if err != nil {
		t.Fatal(err)
	}
	media, err = module.provider(&moduleTestHost{}).ResolveMedia(context.Background(), Task{})
	if err != nil || media.TorrentURL != "https://example.com/a.torrent" || !media.hasBT() {
		t.Fatalf("torrentUrl media = %+v, %v", media, err)
	}

	blockedCode := strings.Replace(code, `resolveMedia() { return { magnet: "magnet:?xt=urn:btih:`+hash+`", fileIndex: 3 }; }`, `resolveMedia() { return { torrentUrl: "https://other.example/a.torrent" }; }`, 1)
	module, err = readModule(writeTestModule(t, manifest, blockedCode))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := module.provider(&moduleTestHost{}).ResolveMedia(context.Background(), Task{}); err == nil || !strings.Contains(err.Error(), "未声明") {
		t.Fatalf("blocked torrentUrl should be rejected, got %v", err)
	}
}
