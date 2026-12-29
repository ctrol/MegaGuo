package core

import (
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
func (m *mockBTTorrent) ReadAt(fileIndex int, offset int64, buf []byte) (int, error) {
	if fileIndex != 0 || offset < 0 || offset >= int64(len(m.data)) {
		return 0, io.EOF
	}
	n := copy(buf, m.data[offset:])
	if n < len(buf) {
		return n, nil
	}
	return n, nil
}
func (m *mockBTTorrent) Close() error { return nil }

type mockBTEngine struct {
	handle  btTorrent
	status  map[string]any
	cancel  string
	resolve string
}

func (m *mockBTEngine) Resolve(ctx context.Context, address string) (btTorrent, error) {
	m.resolve = address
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
func (m *mockBTEngine) Close() error { return nil }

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
