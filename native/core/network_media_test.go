package core

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
)

func mediaTestRequest(t *testing.T, credentials *MediaCredentials) *http.Request {
	t.Helper()
	request, err := http.NewRequest(http.MethodGet, "https://media.example.invalid/video.mp4", nil)
	if err != nil {
		t.Fatal(err)
	}
	mediaRequestHeaders(request, "https://www.example.invalid/watch/1")
	if err := credentials.apply(request); err != nil {
		t.Fatal(err)
	}
	return request
}

func TestMediaCredentialsKeepFetchMetadataByDefault(t *testing.T) {
	request := mediaTestRequest(t, &MediaCredentials{})
	if request.Header.Get("Sec-Fetch-Mode") != "cors" || request.Header.Get("Sec-Fetch-Dest") != "empty" {
		t.Fatalf("默认应保留 Sec-Fetch 头，得到 %v", request.Header)
	}
}

func TestMediaCredentialsOmitFetchMetadata(t *testing.T) {
	var media jsMedia
	if err := json.Unmarshal([]byte(`{"credentials":{"omitFetchMetadata":true}}`), &media); err != nil {
		t.Fatal(err)
	}
	credentials := media.providerMedia().Credentials
	request := mediaTestRequest(t, credentials)
	for _, name := range []string{"Sec-Fetch-Mode", "Sec-Fetch-Dest"} {
		if value, ok := request.Header[name]; ok {
			t.Fatalf("声明 omitFetchMetadata 后不应发送 %s，得到 %q", name, value)
		}
	}
	if !moduleMedia(media.providerMedia()).Credentials.OmitFetchMetadata {
		t.Fatal("回传给模块时丢失 omitFetchMetadata")
	}
}

func TestMediaCredentialsMatchBareAndWwwHosts(t *testing.T) {
	credentials := &MediaCredentials{
		Cookie:  "auth=1",
		Origin:  "https://hgeme.org",
		Referer: "https://hgeme.org/py/1/1",
	}
	request, err := http.NewRequest(http.MethodGet, "https://www.hgeme.org/video.m3u8", nil)
	if err != nil {
		t.Fatal(err)
	}
	mediaRequestHeaders(request, credentials.Referer)
	if err := credentials.apply(request); err != nil {
		t.Fatal(err)
	}
	if request.Header.Get("Cookie") != "auth=1" {
		t.Fatalf("裸域与 www 属同一站点，应携带 Cookie，得到 %q", request.Header.Get("Cookie"))
	}
	other, _ := http.NewRequest(http.MethodGet, "https://cdn.example.invalid/video.m3u8", nil)
	mediaRequestHeaders(other, credentials.Referer)
	if err := credentials.apply(other); err != nil {
		t.Fatal(err)
	}
	if other.Header.Get("Cookie") != "" {
		t.Fatalf("跨站媒体请求不应携带站点 Cookie，得到 %q", other.Header.Get("Cookie"))
	}
}

func TestMediaCredentialsFallbackDropsCookieAndOrigin(t *testing.T) {
	credentials := &MediaCredentials{
		Cookie:  "auth=1",
		Origin:  "https://www.hgeme.org",
		Referer: "https://www.hgeme.org/py/1/1",
	}
	credentials.fallback.Store(true)
	request, err := http.NewRequest(http.MethodGet, "https://www.hgeme.org/video.m3u8", nil)
	if err != nil {
		t.Fatal(err)
	}
	mediaRequestHeaders(request, credentials.Referer)
	if err := credentials.apply(request); err != nil {
		t.Fatal(err)
	}
	if value := request.Header.Get("Cookie"); value != "" {
		t.Fatalf("回退模式不应带 Cookie，得到 %q", value)
	}
	if value := request.Header.Get("Origin"); value != "" {
		t.Fatalf("回退模式不应带 Origin，得到 %q", value)
	}
	if value := request.Header.Get("Referer"); value != "https://www.hgeme.org/" {
		t.Fatalf("回退模式 Referer 应退回站点首页，得到 %q", value)
	}
	if value := request.Header.Get("Sec-Fetch-Mode"); value != "" {
		t.Fatalf("回退模式不应带 Sec-Fetch-Mode，得到 %q", value)
	}
}

func TestFinishProviderMediaUsesProvidedPlaylist(t *testing.T) {
	downloader := &Downloader{}
	playlist := "#EXTM3U\n#EXT-X-TARGETDURATION:4\n#EXTINF:4.0,\nseg-1.ts\n#EXT-X-ENDLIST\n"
	media, err := downloader.finishProviderMedia(context.Background(), ProviderMedia{
		URL:      "https://media.example.invalid/index.m3u8",
		Playlist: playlist,
	}, "hgeme")
	if err != nil {
		t.Fatal(err)
	}
	if media.Playlist != playlist {
		t.Fatalf("应保留站源已取到的播放列表")
	}
	if media.Duration <= 0 {
		t.Fatalf("应解析播放列表时长，得到 %v", media.Duration)
	}
}
