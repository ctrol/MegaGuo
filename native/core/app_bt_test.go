package core

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type mockBTTorrent struct {
	hash  string
	name  string
	files []btFileInfo
	data  []byte
}

func (m *mockBTTorrent) InfoHash() string { return m.hash }
func (m *mockBTTorrent) Name() string     { return m.name }
func (m *mockBTTorrent) Status() map[string]any {
	return map[string]any{"hash": m.hash, "name": m.name, "progress": 1.0}
}
func (m *mockBTTorrent) Files() []btFileInfo { return m.files }
func (m *mockBTTorrent) OpenReader(fileIndex int) (btFileReader, error) {
	if fileIndex != 0 {
		return nil, io.EOF
	}
	return &mockBTFileReader{Reader: bytes.NewReader(m.data)}, nil
}
func (m *mockBTTorrent) Close() error { return nil }

type mockBTFileReader struct {
	*bytes.Reader
	ctx context.Context
}

func (r *mockBTFileReader) Close() error                   { return nil }
func (r *mockBTFileReader) SetContext(ctx context.Context) { r.ctx = ctx }
func (r *mockBTFileReader) SetReadahead(int64)             {}
func (r *mockBTFileReader) SetResponsive()                 {}

type mockBTEngine struct {
	handle btTorrent
	status map[string]any
	cancel string
	source btSource
}

func (m *mockBTEngine) Resolve(ctx context.Context, source btSource) (btTorrent, error) {
	m.source = source
	return m.handle, nil
}
func (m *mockBTEngine) Status(hash string) (map[string]any, bool) {
	if m.status == nil {
		return nil, false
	}
	return m.status, true
}
func (m *mockBTEngine) Cancel(hash string) bool {
	m.cancel = hash
	return m.status != nil
}
func (m *mockBTEngine) SetExtraTrackers([][]string) {}
func (m *mockBTEngine) Close() error                 { return nil }

func TestNormalizeBTAddress(t *testing.T) {
	const hash = "0123456789abcdef0123456789abcdef01234567"
	cases := []struct {
		input string
		hash  string
		ok    bool
	}{
		{"magnet:?xt=urn:btih:" + hash + "&dn=test&tr=http%3A%2F%2Fexample.com", hash, true},
		{"MAGNET:?XT=URN:BTIH:" + strings.ToUpper(hash), hash, true},
		{hash, hash, true},
		{"AERUKZ4JVPG66AJDIVTYTK6N54ASGRLH", hash, true},
		{"magnet:?xt=urn:btih:AERUKZ4JVPG66AJDIVTYTK6N54ASGRLH", hash, true},
		{"http://example.com/file.mp4", "", false},
		{"", "", false},
	}
	for _, item := range cases {
		_, got, err := normalizeBTAddress(item.input)
		if item.ok && (err != nil || got != item.hash) {
			t.Errorf("normalizeBTAddress(%q) = %q, %v; want %q", item.input, got, err, item.hash)
		}
		if !item.ok && err == nil {
			t.Errorf("normalizeBTAddress(%q) 应当失败", item.input)
		}
	}
}

func TestBTMediaAddress(t *testing.T) {
	const hash = "0123456789abcdef0123456789abcdef01234567"
	media := ProviderMedia{InfoHash: strings.ToUpper(hash)}
	address, got, isBT, err := media.btAddress()
	if err != nil || !isBT || got != hash || address != btMagnetPrefix+hash {
		t.Fatalf("btAddress = %q %q %v %v", address, got, isBT, err)
	}
	if _, _, isBT, err := (ProviderMedia{TorrentURL: "https://example.com/a.torrent"}).btAddress(); err != nil || !isBT {
		t.Fatal("torrentUrl 应识别为 BT 媒体")
	}
	if _, _, _, err := (ProviderMedia{Magnet: "magnet:?xt=urn:btih:" + hash, InfoHash: strings.Repeat("f", 40)}).btAddress(); err == nil {
		t.Fatal("磁力与 infoHash 不一致时应报错")
	}
}

func TestSelectBTFileAndContentType(t *testing.T) {
	files := []btFileInfo{
		{Index: 0, Name: "readme.txt", Length: 100},
		{Index: 1, Name: "sample.mp4", Length: 50},
		{Index: 2, Name: "movie.mkv", Length: 80},
	}
	if index, err := selectBTFile(files, -1); err != nil || index != 2 {
		t.Fatalf("selectBTFile = %d, %v", index, err)
	}
	if index, err := selectBTFile(files, 1); err != nil || index != 1 {
		t.Fatalf("selectBTFile explicit = %d, %v", index, err)
	}
	if _, err := selectBTFile(files, 3); err == nil {
		t.Fatal("越界文件序号应报错")
	}
	if btContentType("movie.mkv") != "video/x-matroska" || btContentType("sample.mp4") != "video/mp4" {
		t.Fatal("内容类型映射异常")
	}
}

func TestParseBTRange(t *testing.T) {
	cases := []struct {
		header    string
		size      int64
		start     int64
		end       int64
		ranged    bool
		expectErr bool
	}{
		{"", 100, 0, 99, false, false},
		{"bytes=10-", 100, 10, 99, true, false},
		{"bytes=10-19", 100, 10, 19, true, false},
		{"bytes=0-999", 100, 0, 99, true, false},
		{"bytes=-10", 100, 90, 99, true, false},
		{"bytes=-200", 100, 0, 99, true, false},
		{"bytes=100-120", 100, 0, 0, false, true},
		{"bytes=20-10", 100, 0, 0, false, true},
		{"bytes=0-1,2-3", 100, 0, 0, false, true},
	}
	for _, item := range cases {
		start, end, ranged, err := parseBTRange(item.header, item.size)
		if (err != nil) != item.expectErr {
			t.Errorf("parseBTRange(%q, %d) err = %v", item.header, item.size, err)
			continue
		}
		if !item.expectErr && (start != item.start || end != item.end || ranged != item.ranged) {
			t.Errorf("parseBTRange(%q, %d) = %d,%d,%v; want %d,%d,%v",
				item.header, item.size, start, end, ranged, item.start, item.end, item.ranged)
		}
	}
}

func TestNativeServeBTRange(t *testing.T) {
	const hash = "0123456789abcdef0123456789abcdef01234567"
	data := []byte("0123456789abcdefghij")
	mock := &mockBTEngine{handle: &mockBTTorrent{
		hash:  hash,
		name:  "sample.mp4",
		files: []btFileInfo{{Index: 0, Name: "sample.mp4", Length: int64(len(data))}},
		data:  data,
	}}
	stream := &nativeStreamServer{downloader: &Downloader{bt: mock}}
	asset := nativeStreamAsset{kind: "bt", btHash: hash, btFile: 0, contentType: "video/mp4"}

	request := httptest.NewRequest(http.MethodGet, "/token/media", nil)
	request.Header.Set("Range", "bytes=4-9")
	recorder := httptest.NewRecorder()
	stream.nativeServeBT(context.Background(), recorder, request, asset)
	if recorder.Code != http.StatusPartialContent {
		t.Fatalf("状态码 = %d, want 206; body=%q", recorder.Code, recorder.Body.String())
	}
	if got := recorder.Header().Get("Content-Range"); got != "bytes 4-9/20" {
		t.Fatalf("Content-Range = %q", got)
	}
	if got := recorder.Body.String(); got != "456789" {
		t.Fatalf("Range 内容 = %q, want 456789", got)
	}

	head := httptest.NewRequest(http.MethodHead, "/token/media", nil)
	headRecorder := httptest.NewRecorder()
	stream.nativeServeBT(context.Background(), headRecorder, head, asset)
	if headRecorder.Code != http.StatusOK || headRecorder.Body.Len() != 0 {
		t.Fatalf("HEAD 响应异常：%d %q", headRecorder.Code, headRecorder.Body.String())
	}
}

func TestNativeOpenBTPlayback(t *testing.T) {
	const hash = "0123456789abcdef0123456789abcdef01234567"
	data := []byte("0123456789abcdefghij")
	mock := &mockBTEngine{handle: &mockBTTorrent{
		hash:  hash,
		name:  "sample.mp4",
		files: []btFileInfo{{Index: 0, Name: "sample.mp4", Length: int64(len(data))}},
		data:  data,
	}}
	engine := &nativeEngine{downloader: &Downloader{bt: mock}}
	choice := nativePlaybackChoice{source: "btmod", media: []ProviderMedia{{Magnet: "magnet:?xt=urn:btih:" + hash, FileIndex: -1}}}
	plan, err := engine.nativeOpenBTPlayback(context.Background(), choice, choice.media[0])
	if err != nil {
		t.Fatal(err)
	}
	if plan.URL == "" || plan.Session == "" {
		t.Fatalf("plan = %+v", plan)
	}
	if mock.source.Hash != hash || mock.source.FileIndex != -1 {
		t.Fatalf("source = %+v", mock.source)
	}
	request, _ := http.NewRequest(http.MethodGet, plan.URL, nil)
	request.Header.Set("Range", "bytes=0-4")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, _ := io.ReadAll(response.Body)
	if response.StatusCode != http.StatusPartialContent || string(body) != "01234" {
		t.Fatalf("status=%d body=%q", response.StatusCode, body)
	}
	engine.nativeReleasePlayback(plan.Session)
}

func TestPrepareBTSourceFromTorrentURL(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		_, _ = writer.Write([]byte("d4:infod4:name4:testee"))
	}))
	defer server.Close()
	engine := &nativeEngine{downloader: &Downloader{client: server.Client()}}
	source, err := engine.prepareBTSource(context.Background(), ProviderMedia{TorrentURL: server.URL + "/a.torrent", FileIndex: 2})
	if err != nil {
		t.Fatal(err)
	}
	if string(source.Torrent) != "d4:infod4:name4:testee" || source.Hash != "" || source.FileIndex != 2 {
		t.Fatalf("source = %+v", source)
	}
	if _, err := engine.prepareBTSource(context.Background(), ProviderMedia{TorrentURL: "ftp://example.com/a.torrent"}); err == nil {
		t.Fatal("非 HTTP 种子地址应失败")
	}
}
