package core

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestBrowserChannelRoundTrip(t *testing.T) {
	channel := &browserChannel{pending: map[string]*browserChannelJob{}}
	channel.setActive(true)
	if !channel.shouldRoute("https://www.seedhub.cc/categories/1/movies/") {
		t.Fatal("seedhub 请求应走浏览器通道")
	}
	if channel.shouldRoute("https://example.com/") {
		t.Fatal("非目标站点不应走浏览器通道")
	}

	done := make(chan HTTPResponse, 1)
	go func() {
		resp, handled, err := channel.roundTrip(context.Background(), HTTPRequest{
			Method: "GET",
			URL:    "https://www.seedhub.cc/categories/1/movies/",
			Header: map[string]string{"Accept": "text/html"},
		})
		if err != nil || !handled {
			t.Errorf("浏览器通道返回失败: handled=%v err=%v", handled, err)
			return
		}
		done <- resp
	}()

	var requests []browserChannelRequest
	deadline := time.Now().Add(2 * time.Second)
	for len(requests) == 0 && time.Now().Before(deadline) {
		requests = channel.pendingRequests()
		if len(requests) == 0 {
			time.Sleep(5 * time.Millisecond)
		}
	}
	if len(requests) != 1 {
		t.Fatalf("期望 1 个待处理请求，实际 %d", len(requests))
	}
	if again := channel.pendingRequests(); len(again) != 0 {
		t.Fatal("同一请求不应重复派发")
	}
	body := "<html>SeedHub</html>"
	channel.complete(requests[0].ID, browserChannelResult{
		Status:  200,
		Headers: map[string][]string{"Content-Type": {"text/html"}},
		Body:    base64.StdEncoding.EncodeToString([]byte(body)),
		URL:     requests[0].URL,
	})
	select {
	case resp := <-done:
		if string(resp.Body) != body || resp.Status != 200 {
			t.Fatalf("响应不符合预期: status=%d body=%q", resp.Status, string(resp.Body))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("浏览器通道等待结果超时")
	}
}

func TestBrowserChannelChallengeMarksNeedsVerification(t *testing.T) {
	channel := &browserChannel{pending: map[string]*browserChannelJob{}}
	channel.setActive(true)
	done := make(chan HTTPResponse, 1)
	go func() {
		resp, _, _ := channel.roundTripOnce(context.Background(), HTTPRequest{
			Method: "GET", URL: "https://www.seedhub.cc/",
		})
		done <- resp
	}()
	var requests []browserChannelRequest
	deadline := time.Now().Add(2 * time.Second)
	for len(requests) == 0 && time.Now().Before(deadline) {
		requests = channel.pendingRequests()
		if len(requests) == 0 {
			time.Sleep(5 * time.Millisecond)
		}
	}
	challenge := "<html><title>Just a moment...</title></html>"
	channel.complete(requests[0].ID, browserChannelResult{
		Status:  403,
		Headers: map[string][]string{"cf-mitigated": {"challenge"}},
		Body:    base64.StdEncoding.EncodeToString([]byte(challenge)),
	})
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("等待挑战响应超时")
	}
	status := channel.status()
	if !status.Active || !status.NeedsVerification {
		t.Fatalf("挑战响应后应保留会话并标记需验证，由浏览器侧自动续期: %+v", status)
	}
	if !isBrowserChallengeResponse(403, map[string][]string{"cf-mitigated": {"challenge"}}, []byte(strings.Repeat("x", 10))) {
		t.Fatal("cf-mitigated challenge 应被识别")
	}
}

func TestBrowserChannelReplaysAfterChallenge(t *testing.T) {
	channel := &browserChannel{pending: map[string]*browserChannelJob{}}
	channel.setActive(true)
	done := make(chan HTTPResponse, 1)
	go func() {
		resp, _, _ := channel.roundTrip(context.Background(), HTTPRequest{
			Method: "GET", URL: "https://www.seedhub.cc/categories/1/movies/",
		})
		done <- resp
	}()

	var attempts int
	deadline := time.Now().Add(4 * time.Second)
	for attempts < 2 && time.Now().Before(deadline) {
		var requests []browserChannelRequest
		for len(requests) == 0 && time.Now().Before(deadline) {
			requests = channel.pendingRequests()
			if len(requests) == 0 {
				time.Sleep(5 * time.Millisecond)
			}
		}
		if len(requests) == 0 {
			break
		}
		attempts++
		result := browserChannelResult{
			Status:  200,
			Headers: map[string][]string{"Content-Type": {"text/html"}},
			Body:    base64.StdEncoding.EncodeToString([]byte("<html>ok</html>")),
			URL:     requests[0].URL,
		}
		if attempts == 1 {
			result.Status = 403
			result.Headers["cf-mitigated"] = []string{"challenge"}
			result.Body = base64.StdEncoding.EncodeToString([]byte("<html><title>Just a moment...</title></html>"))
		}
		channel.complete(requests[0].ID, result)
	}
	select {
	case resp := <-done:
		if attempts != 2 || resp.Status != 200 {
			t.Fatalf("挑战后应自动重放一次并成功，实际 attempts=%d status=%d", attempts, resp.Status)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("等待挑战自动重放超时")
	}
}

func TestBrowserChannelFollowsModuleDescriptor(t *testing.T) {
	defer Unregister("browsermod")
	Register(SourceDescriptor{
		ID:             "browsermod",
		Name:           "Browser Mod",
		StaticHosts:    []string{"browser.example"},
		BrowserSession: true,
	}, func(Host) Provider { return nil })
	channel := &browserChannel{pending: map[string]*browserChannelJob{}}
	channel.setActive(true)
	if !channel.shouldRoute("https://browser.example/page") {
		t.Fatal("声明 browserSession 的模块域名应走浏览器通道")
	}
	if !channel.shouldRoute("https://www.seedhub.cc/") {
		t.Fatal("旧 SeedHub 域名仍应走浏览器通道")
	}
	if channel.shouldRoute("https://other.example/") {
		t.Fatal("未声明 browserSession 的域名不应走浏览器通道")
	}
}

func TestBrowserChannelNormalizesMethod(t *testing.T) {
	cases := map[string]string{
		"":                 "GET",
		"   ":              "GET",
		"get":              "GET",
		" post ":           "POST",
		"GET\r\nX-Evil: 1": "GET",
		"中文":               "GET",
	}
	for input, want := range cases {
		if got := normalizeBrowserHTTPMethod(input); got != want {
			t.Errorf("normalizeBrowserHTTPMethod(%q) = %q, want %q", input, got, want)
		}
	}

	channel := &browserChannel{pending: map[string]*browserChannelJob{}}
	channel.setActive(true)
	done := make(chan HTTPResponse, 1)
	go func() {
		resp, _, _ := channel.roundTrip(context.Background(), HTTPRequest{
			Method: "", URL: "https://www.seedhub.cc/",
		})
		done <- resp
	}()
	var requests []browserChannelRequest
	deadline := time.Now().Add(2 * time.Second)
	for len(requests) == 0 && time.Now().Before(deadline) {
		requests = channel.pendingRequests()
		if len(requests) == 0 {
			time.Sleep(5 * time.Millisecond)
		}
	}
	if len(requests) != 1 || requests[0].Method != "GET" {
		t.Fatalf("空 method 应归一化为 GET，实际 %+v", requests)
	}
	channel.complete(requests[0].ID, browserChannelResult{Status: 200, URL: requests[0].URL})
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("等待空 method 请求超时")
	}
}

func TestCoverDownloadUsesBrowserChannel(t *testing.T) {
	downloader := &Downloader{client: http.DefaultClient}
	channel := downloader.browserChannel()
	channel.setActive(true)
	cache := newNativeCoverCache(t.TempDir(), downloader)
	png := append([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}, bytes.Repeat([]byte{0x44, 0x55}, 40)...)
	address := "https://www.seedhub.cc/uploads/poster.jpg"

	done := make(chan []byte, 1)
	failed := make(chan error, 1)
	go func() {
		data, err := cache.download(context.Background(), "seedhub", address, "https://www.seedhub.cc/")
		if err != nil {
			failed <- err
			return
		}
		done <- data
	}()

	var requests []browserChannelRequest
	deadline := time.Now().Add(2 * time.Second)
	for len(requests) == 0 && time.Now().Before(deadline) {
		requests = channel.pendingRequests()
		if len(requests) == 0 {
			time.Sleep(5 * time.Millisecond)
		}
	}
	if len(requests) != 1 || requests[0].URL != address || requests[0].Method != "GET" {
		t.Fatalf("封面请求应走浏览器通道，实际 %+v", requests)
	}
	channel.complete(requests[0].ID, browserChannelResult{
		Status:  200,
		Headers: map[string][]string{"Content-Type": {"image/jpeg"}},
		Body:    base64.StdEncoding.EncodeToString(png),
		URL:     address,
	})
	select {
	case data := <-done:
		if !bytes.Equal(data, png) {
			t.Fatalf("浏览器通道封面数据不符合预期: len=%d", len(data))
		}
	case err := <-failed:
		t.Fatalf("浏览器通道封面下载失败: %v", err)
	case <-time.After(2 * time.Second):
		t.Fatal("等待封面下载超时")
	}
}

func TestCoverDownloadRetriesBrowserChannelFailure(t *testing.T) {
	downloader := &Downloader{client: http.DefaultClient}
	channel := downloader.browserChannel()
	channel.setActive(true)
	cache := newNativeCoverCache(t.TempDir(), downloader)
	png := append([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}, bytes.Repeat([]byte{0x44, 0x55}, 40)...)
	address := "https://www.seedhub.cc/uploads/poster-retry.jpg"

	done := make(chan []byte, 1)
	failed := make(chan error, 1)
	go func() {
		data, err := cache.download(context.Background(), "seedhub", address, "https://www.seedhub.cc/")
		if err != nil {
			failed <- err
			return
		}
		done <- data
	}()

	for attempt := 0; attempt < 2; attempt++ {
		var requests []browserChannelRequest
		deadline := time.Now().Add(3 * time.Second)
		for len(requests) == 0 && time.Now().Before(deadline) {
			requests = channel.pendingRequests()
			if len(requests) == 0 {
				time.Sleep(5 * time.Millisecond)
			}
		}
		if len(requests) != 1 {
			t.Fatalf("第 %d 次封面请求未进入浏览器通道", attempt+1)
		}
		result := browserChannelResult{
			Status:  200,
			Headers: map[string][]string{"Content-Type": {"image/jpeg"}},
			Body:    base64.StdEncoding.EncodeToString(png),
			URL:     address,
		}
		if attempt == 0 {
			result.Status = 403
			result.Body = ""
		}
		channel.complete(requests[0].ID, result)
	}
	select {
	case data := <-done:
		if !bytes.Equal(data, png) {
			t.Fatal("封面重试后应返回有效图片")
		}
	case err := <-failed:
		t.Fatalf("封面偶发失败应自动重试: %v", err)
	case <-time.After(2 * time.Second):
		t.Fatal("等待封面重试超时")
	}
}

func TestConcurrentCoverDownloadsUseBrowserChannel(t *testing.T) {
	downloader := &Downloader{client: http.DefaultClient}
	channel := downloader.browserChannel()
	channel.setActive(true)
	cache := newNativeCoverCache(t.TempDir(), downloader)
	png := append([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}, bytes.Repeat([]byte{0x44, 0x55}, 40)...)
	const count = 6
	results := make(chan error, count)
	for i := 0; i < count; i++ {
		address := fmt.Sprintf("https://www.seedhub.cc/uploads/poster-%d.jpg", i)
		go func() {
			_, err := cache.download(context.Background(), "seedhub", address, "https://www.seedhub.cc/")
			results <- err
		}()
	}
	seen := map[string]bool{}
	deadline := time.Now().Add(3 * time.Second)
	for len(seen) < count && time.Now().Before(deadline) {
		for _, req := range channel.pendingRequests() {
			if seen[req.URL] {
				continue
			}
			seen[req.URL] = true
			channel.complete(req.ID, browserChannelResult{
				Status:  200,
				Headers: map[string][]string{"Content-Type": {"image/jpeg"}},
				Body:    base64.StdEncoding.EncodeToString(png),
				URL:     req.URL,
			})
		}
		if len(seen) < count {
			time.Sleep(5 * time.Millisecond)
		}
	}
	if len(seen) != count {
		t.Fatalf("并发封面请求应全部进入浏览器通道，实际 %d/%d", len(seen), count)
	}
	for i := 0; i < count; i++ {
		if err := <-results; err != nil {
			t.Fatalf("并发封面下载失败: %v", err)
		}
	}
}

type countingRoundTripper struct {
	calls atomic.Int32
}

func (rt *countingRoundTripper) RoundTrip(*http.Request) (*http.Response, error) {
	rt.calls.Add(1)
	return &http.Response{
		StatusCode: http.StatusForbidden,
		Header:     http.Header{"Cf-Mitigated": []string{"challenge"}},
		Body:       http.NoBody,
	}, nil
}

func TestBrowserSessionSiteDoesNotFallbackToPlainHTTP(t *testing.T) {
	rt := &countingRoundTripper{}
	downloader := &Downloader{client: &http.Client{Transport: rt}}
	channel := downloader.browserChannel()
	channel.setActive(false)

	_, err := downloader.Fetch(context.Background(), HTTPRequest{
		Label: "SeedHub", Method: "GET", URL: "https://www.seedhub.cc/categories/1/movies/",
	})
	if err == nil || !strings.Contains(err.Error(), "站点验证") {
		t.Fatalf("未验证时应提示站点验证，实际 %v", err)
	}
	if rt.calls.Load() != 0 {
		t.Fatalf("未验证时不应退回普通 HTTP，实际发起 %d 次请求", rt.calls.Load())
	}
	if !channel.status().NeedsVerification {
		t.Fatal("应标记需要浏览器验证")
	}

	cache := newNativeCoverCache(t.TempDir(), downloader)
	if _, err := cache.download(context.Background(), "seedhub", "https://www.seedhub.cc/uploads/poster.jpg", "https://www.seedhub.cc/"); err == nil || !strings.Contains(err.Error(), "站点验证") {
		t.Fatalf("封面未验证时应提示站点验证，实际 %v", err)
	}
	if rt.calls.Load() != 0 {
		t.Fatalf("封面未验证时不应退回普通 HTTP，实际发起 %d 次请求", rt.calls.Load())
	}
}

func TestBrowserChannelImageChallengeKeepsSession(t *testing.T) {
	channel := &browserChannel{pending: map[string]*browserChannelJob{}}
	channel.setActive(true)
	done := make(chan HTTPResponse, 1)
	go func() {
		resp, _, _ := channel.roundTrip(context.Background(), HTTPRequest{
			Method: "GET", URL: "https://www.seedhub.cc/uploads/poster.jpg",
			Header: map[string]string{"Accept": "image/webp,image/jpeg,*/*;q=0.5"},
		})
		done <- resp
	}()
	var requests []browserChannelRequest
	deadline := time.Now().Add(2 * time.Second)
	for len(requests) == 0 && time.Now().Before(deadline) {
		requests = channel.pendingRequests()
		if len(requests) == 0 {
			time.Sleep(5 * time.Millisecond)
		}
	}
	if len(requests) != 1 || requests[0].Document {
		t.Fatalf("图片请求应标记为非文档请求，实际 %+v", requests)
	}
	challenge := "<html><title>Just a moment...</title></html>"
	channel.complete(requests[0].ID, browserChannelResult{
		Status:  403,
		Headers: map[string][]string{"cf-mitigated": {"challenge"}},
		Body:    base64.StdEncoding.EncodeToString([]byte(challenge)),
	})
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("等待图片挑战响应超时")
	}
	status := channel.status()
	if !status.Active || !status.NeedsVerification {
		t.Fatalf("图片挑战不应停用整个会话: %+v", status)
	}
}

func TestBrowserChannelPendingRequestsRespectsWindow(t *testing.T) {
	channel := &browserChannel{pending: map[string]*browserChannelJob{}}
	channel.setActive(true)
	const count = 4
	done := make(chan error, count)
	for i := 0; i < count; i++ {
		go func() {
			_, _, err := channel.roundTripOnce(context.Background(), HTTPRequest{
				Method: "GET", URL: "https://www.seedhub.cc/uploads/poster.jpg",
			})
			done <- err
		}()
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		channel.mu.Lock()
		pending := len(channel.pending)
		channel.mu.Unlock()
		if pending == count {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	first := channel.pendingRequestsLimit(2)
	if len(first) != 2 {
		t.Fatalf("窗口上限 2 应返回 2 个请求，实际 %d", len(first))
	}
	second := channel.pendingRequestsLimit(2)
	if len(second) != 2 {
		t.Fatalf("剩余 2 个请求应被派发，实际 %d", len(second))
	}
	if again := channel.pendingRequestsLimit(2); len(again) != 0 {
		t.Fatalf("已派发请求不应重复返回，实际 %d", len(again))
	}
	for _, req := range append(first, second...) {
		channel.complete(req.ID, browserChannelResult{
			Status: 200,
			Body:   base64.StdEncoding.EncodeToString([]byte("ok")),
			URL:    req.URL,
		})
	}
	for i := 0; i < count; i++ {
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("窗口内请求应成功完成: %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("等待窗口内请求完成超时")
		}
	}
}

func TestBrowserChannelQueueWaitDoesNotConsumeTimeout(t *testing.T) {
	channel := &browserChannel{pending: map[string]*browserChannelJob{}}
	channel.setActive(true)
	done := make(chan error, 1)
	go func() {
		_, _, err := channel.roundTripOnce(context.Background(), HTTPRequest{
			Method: "GET", URL: "https://www.seedhub.cc/uploads/slow.jpg",
			Timeout: 80 * time.Millisecond,
		})
		done <- err
	}()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		channel.mu.Lock()
		pending := len(channel.pending)
		channel.mu.Unlock()
		if pending == 1 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	// 故意让请求在队列里等待超过单次请求超时时间，再由浏览器派发。
	time.Sleep(180 * time.Millisecond)
	requests := channel.pendingRequestsLimit(1)
	if len(requests) != 1 {
		t.Fatalf("等待派发的请求应仍在队列中，实际 %d", len(requests))
	}
	channel.complete(requests[0].ID, browserChannelResult{
		Status: 200,
		Body:   base64.StdEncoding.EncodeToString([]byte("ok")),
		URL:    requests[0].URL,
	})
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("排队时间不应计入请求超时: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("等待排队请求完成超时")
	}
}

func TestBrowserChannelDispatchesDocumentBeforeImages(t *testing.T) {
	channel := &browserChannel{pending: map[string]*browserChannelJob{}}
	channel.setActive(true)
	const images = 3
	imageDone := make(chan HTTPResponse, images)
	for i := 0; i < images; i++ {
		go func(index int) {
			resp, _, _ := channel.roundTripOnce(context.Background(), HTTPRequest{
				Method:  "GET",
				URL:     fmt.Sprintf("https://www.seedhub.cc/uploads/poster-%d.jpg", index),
				Header:  map[string]string{"Accept": "image/jpeg"},
				Timeout: 2 * time.Second,
			})
			imageDone <- resp
		}(i)
	}
	waitPending := func(want int) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			channel.mu.Lock()
			pending := len(channel.pending)
			channel.mu.Unlock()
			if pending == want {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("等待 %d 个待处理请求超时", want)
	}
	waitPending(images)
	docDone := make(chan error, 1)
	go func() {
		_, _, err := channel.roundTripOnce(context.Background(), HTTPRequest{
			Method:  "GET",
			URL:     "https://www.seedhub.cc/categories/1/movies/",
			Header:  map[string]string{"Accept": "text/html"},
			Timeout: 2 * time.Second,
		})
		docDone <- err
	}()
	waitPending(images + 1)

	first := channel.pendingRequestsLimit(1)
	if len(first) != 1 || !first[0].Document {
		t.Fatalf("页面文档请求应优先于封面派发，实际 %+v", first)
	}
	if first[0].TimeoutMS != 2000 {
		t.Fatalf("应把请求超时透传给浏览器脚本，实际 %d", first[0].TimeoutMS)
	}
	channel.complete(first[0].ID, browserChannelResult{
		Status: 200,
		Body:   base64.StdEncoding.EncodeToString([]byte("<html>ok</html>")),
		URL:    first[0].URL,
	})
	select {
	case err := <-docDone:
		if err != nil {
			t.Fatalf("页面文档请求应成功: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("等待页面文档请求完成超时")
	}

	rest := channel.pendingRequestsLimit(images)
	if len(rest) != images {
		t.Fatalf("剩余封面请求应全部派发，实际 %d", len(rest))
	}
	for _, req := range rest {
		channel.complete(req.ID, browserChannelResult{
			Status: 200,
			Body:   base64.StdEncoding.EncodeToString([]byte("ok")),
			URL:    req.URL,
		})
	}
	for i := 0; i < images; i++ {
		select {
		case <-imageDone:
		case <-time.After(2 * time.Second):
			t.Fatal("等待封面请求完成超时")
		}
	}
}

func TestBrowserChannelWaitActiveWaitsForSessionRestore(t *testing.T) {
	channel := &browserChannel{pending: map[string]*browserChannelJob{}}
	channel.setActive(false)
	go func() {
		time.Sleep(30 * time.Millisecond)
		channel.setActive(true)
	}()
	if !channel.waitActive(context.Background(), time.Second) {
		t.Fatal("会话激活后等待应返回 true")
	}
	channel.setActive(false)
	start := time.Now()
	if channel.waitActive(context.Background(), 40*time.Millisecond) {
		t.Fatal("会话未激活时等待应超时返回 false")
	}
	if time.Since(start) < 30*time.Millisecond {
		t.Fatal("等待时间不应明显短于超时")
	}
}
