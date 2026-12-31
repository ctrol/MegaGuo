package core

import (
	"context"
	"encoding/base64"
	"strings"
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

func TestBrowserChannelChallengeDisablesSession(t *testing.T) {
	channel := &browserChannel{pending: map[string]*browserChannelJob{}}
	channel.setActive(true)
	done := make(chan HTTPResponse, 1)
	go func() {
		resp, _, _ := channel.roundTrip(context.Background(), HTTPRequest{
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
	if status.Active || !status.NeedsVerification {
		t.Fatalf("挑战响应后应停用会话并标记需验证: %+v", status)
	}
	if !isBrowserChallengeResponse(403, map[string][]string{"cf-mitigated": {"challenge"}}, []byte(strings.Repeat("x", 10))) {
		t.Fatal("cf-mitigated challenge 应被识别")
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
		"":                "GET",
		"   ":             "GET",
		"get":             "GET",
		" post ":          "POST",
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
