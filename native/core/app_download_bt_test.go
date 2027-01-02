package core

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type fakeBTReader struct {
	*strings.Reader
}

func (r *fakeBTReader) Close() error               { return nil }
func (r *fakeBTReader) SetContext(context.Context) {}
func (r *fakeBTReader) SetReadahead(int64)         {}
func (r *fakeBTReader) SetResponsive()             {}

type fakeBTTorrent struct {
	name  string
	files []btFileInfo
	body  []byte
}

func (t *fakeBTTorrent) InfoHash() string       { return "0123456789abcdef0123456789abcdef01234567" }
func (t *fakeBTTorrent) Name() string           { return t.name }
func (t *fakeBTTorrent) Status() map[string]any { return map[string]any{} }
func (t *fakeBTTorrent) Files() []btFileInfo    { return t.files }
func (t *fakeBTTorrent) Close() error           { return nil }
func (t *fakeBTTorrent) OpenReader(int) (btFileReader, error) {
	return &fakeBTReader{Reader: strings.NewReader(string(t.body))}, nil
}

type fakeBTEngine struct {
	torrent btTorrent
}

func (e *fakeBTEngine) Resolve(context.Context, btSource) (btTorrent, error) { return e.torrent, nil }
func (e *fakeBTEngine) Status(string) (map[string]any, bool)                 { return nil, false }
func (e *fakeBTEngine) Cancel(string) bool                                   { return false }
func (e *fakeBTEngine) SetExtraTrackers([][]string)                          {}
func (e *fakeBTEngine) Close() error                                         { return nil }

func TestSafeBTDownloadName(t *testing.T) {
	cases := []struct {
		raw  string
		want string
	}{
		{"Wayne's.World.2.1993.1080p.mkv", "Wayne's.World.2.1993.1080p.mkv"},
		{"../../etc/passwd", "passwd"},
		{"folder\\sub:file.mp4", "sub_file.mp4"},
		{"", "bt-4.bin"},
		{"...", "bt-5.bin"},
	}
	for i, tc := range cases {
		if got := safeBTDownloadName(tc.raw, i+1); got != tc.want {
			t.Errorf("safeBTDownloadName(%q, %d) = %q, want %q", tc.raw, i+1, got, tc.want)
		}
	}
}

func TestTransferBTWritesCompletedFile(t *testing.T) {
	manager := newTestDownloadManager(t, "bt-download-test")
	body := []byte("fake-bt-video-content")
	manager.engine = &nativeEngine{downloader: &Downloader{bt: &fakeBTEngine{
		torrent: &fakeBTTorrent{
			name:  "Waynes World 2",
			files: []btFileInfo{{Index: 0, Name: "Waynes.World.2.1993.1080p.mkv", Length: int64(len(body))}},
			body:  body,
		},
	}}}
	job := nativeDownloadJob{ID: nativeDownloadID("bt-download-test:1", 1), Drama: testDownloadDrama("bt-download-test", "1"), Index: 1}
	media := ProviderMedia{Magnet: "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567", Quality: 1080}
	result, err := manager.transferMedia(context.Background(), job, media)
	if err != nil {
		t.Fatalf("transferMedia(BT) failed: %v", err)
	}
	if result.file != "Waynes.World.2.1993.1080p.mkv" {
		t.Fatalf("unexpected result file %q", result.file)
	}
	data, err := os.ReadFile(filepath.Join(manager.jobDirectory(job), result.file))
	if err != nil {
		t.Fatalf("read downloaded file: %v", err)
	}
	if string(data) != string(body) {
		t.Fatalf("downloaded content = %q, want %q", data, body)
	}
	if result.quality != 1080 {
		t.Fatalf("unexpected quality %d", result.quality)
	}
}
