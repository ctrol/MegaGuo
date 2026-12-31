package core

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// browserChannel 把指定站点的请求转交给 App 内的真实浏览器会话（WKWebView / Android WebView），
// 用于通过绑定 Cookie、User-Agent 与 TLS 指纹的 Cloudflare 校验。
type browserChannel struct {
	mu          sync.Mutex
	active      bool
	activated   chan struct{}
	nextID      int64
	nextSeq     int64
	pending     map[string]*browserChannelJob
	needsVerify atomic.Bool
}

type browserChannelJob struct {
	request    browserChannelRequest
	done       chan browserChannelResult
	ready      chan struct{}
	dispatched bool
	document   bool
	sequence   int64
}

type browserChannelRequest struct {
	ID        string            `json:"id"`
	Method    string            `json:"method"`
	URL       string            `json:"url"`
	Headers   map[string]string `json:"headers"`
	Body      string            `json:"body"`
	Document  bool              `json:"document"`
	TimeoutMS int               `json:"timeoutMs,omitempty"`
}

type browserChannelResult struct {
	Status  int                 `json:"status"`
	Headers map[string][]string `json:"headers"`
	Body    string              `json:"body"`
	URL     string              `json:"url"`
	Error   string              `json:"error"`
}

type browserChannelStatus struct {
	Active            bool `json:"active"`
	NeedsVerification bool `json:"needsVerification"`
	Pending           int  `json:"pending"`
}

func (d *Downloader) browserChannel() *browserChannel {
	d.browserOnce.Do(func() {
		d.browser = &browserChannel{
			pending:   map[string]*browserChannelJob{},
			activated: make(chan struct{}),
		}
	})
	return d.browser
}

// browserSessionDefaultHosts 兼容尚未声明 browserSession 的旧 SeedHub 模块。
var browserSessionDefaultHosts = []string{"www.seedhub.cc", "seedhub.cc"}

func isBrowserChannelHost(hostname string) bool {
	host := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(hostname), "."))
	if host == "" {
		return false
	}
	for _, descriptor := range registeredDescriptors() {
		if !descriptor.BrowserSession {
			continue
		}
		for _, static := range descriptor.StaticHosts {
			if browserChannelHostMatches(host, static) {
				return true
			}
		}
		if descriptor.MatchesHost != nil && descriptor.MatchesHost(host) {
			return true
		}
	}
	for _, static := range browserSessionDefaultHosts {
		if browserChannelHostMatches(host, static) {
			return true
		}
	}
	return false
}

func browserChannelHostMatches(host, declared string) bool {
	declared = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(declared), "."))
	if declared == "" {
		return false
	}
	return host == declared || strings.HasSuffix(host, "."+declared)
}

func browserChannelURL(raw string) bool {
	parsed, err := url.Parse(raw)
	return err == nil && isBrowserChannelHost(parsed.Hostname())
}

// isValidBrowserHTTPMethod 按 RFC 7230 tchar 校验 HTTP method，
// 避免空字符串或非法字符被送入 WebView fetch 时触发 "Method is not a valid HTTP token"。
func isValidBrowserHTTPMethod(method string) bool {
	if method == "" {
		return false
	}
	for _, r := range method {
		if r > 0x7f || !isBrowserHTTPTokenChar(r) {
			return false
		}
	}
	return true
}

func isBrowserHTTPTokenChar(r rune) bool {
	return (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') ||
		strings.ContainsRune("!#$%&'*+-.^_`|~", r)
}

func normalizeBrowserHTTPMethod(method string) string {
	normalized := strings.ToUpper(strings.TrimSpace(method))
	if !isValidBrowserHTTPMethod(normalized) {
		return "GET"
	}
	return normalized
}

func isBrowserChallengeResponse(status int, header map[string][]string, body []byte) bool {
	if status != 403 && status != 429 {
		return false
	}
	for key, values := range header {
		if !strings.EqualFold(key, "cf-mitigated") {
			continue
		}
		for _, value := range values {
			if strings.Contains(strings.ToLower(value), "challenge") {
				return true
			}
		}
	}
	preview := strings.ToLower(string(body[:min(len(body), 4096)]))
	return strings.Contains(preview, "just a moment") || strings.Contains(preview, "请稍候")
}

// handleChallenge 在 Cloudflare 挑战时标记需要重新验证，但不直接停用会话：
// App 侧会先尝试重新加载首页自动续期访问凭证，只有确实需要人工交互时才调用
// detach 停用。这样可避免偶发 403 让整个加载更多流程直接失败。
func (channel *browserChannel) handleChallenge(_ bool, status int, header map[string][]string, bodyB64, errText string) {
	if !strings.Contains(strings.ToLower(errText), "challenge") && status != 403 && status != 429 {
		return
	}
	body, _ := base64.StdEncoding.DecodeString(bodyB64)
	if !isBrowserChallengeResponse(status, header, body) {
		return
	}
	channel.needsVerify.Store(true)
}

func isBrowserDocumentRequest(input HTTPRequest) bool {
	accept := strings.ToLower(input.Header["Accept"])
	return accept == "" || strings.Contains(accept, "text/html")
}

func (channel *browserChannel) status() browserChannelStatus {
	channel.mu.Lock()
	defer channel.mu.Unlock()
	return browserChannelStatus{
		Active:            channel.active,
		NeedsVerification: channel.needsVerify.Load(),
		Pending:           len(channel.pending),
	}
}

func (channel *browserChannel) setActive(active bool) {
	channel.mu.Lock()
	channel.active = active
	if active {
		channel.needsVerify.Store(false)
		if channel.activated != nil {
			close(channel.activated)
			channel.activated = nil
		}
	} else if channel.activated == nil {
		channel.activated = make(chan struct{})
	}
	channel.mu.Unlock()
}

// waitActive 等待浏览器会话变为激活状态，最多等待 timeout。
// App 冷启动或从后台恢复时会自动重建并激活会话，启动瞬间发出的页面请求
// 稍等片刻即可直接成功，不必报错让用户重新验证。
func (channel *browserChannel) waitActive(ctx context.Context, timeout time.Duration) bool {
	if channel == nil {
		return false
	}
	channel.mu.Lock()
	if channel.active {
		channel.mu.Unlock()
		return true
	}
	wait := channel.activated
	channel.mu.Unlock()
	if wait == nil {
		return false
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-wait:
		return true
	case <-timer.C:
		return false
	case <-ctx.Done():
		return false
	}
}

func (channel *browserChannel) shouldRoute(rawURL string) bool {
	if !channel.status().Active {
		return false
	}
	return browserChannelURL(rawURL)
}

func (channel *browserChannel) pendingRequests() []browserChannelRequest {
	return channel.pendingRequestsLimit(0)
}

// pendingRequestsLimit 只派发窗口内尚未派发的请求。调用方按需拉取（如 App 侧
// 同时只跑 4 个封面），避免一次性把整批封面取走、排队等待时间吃掉请求超时。
// 派发顺序按「页面文档优先、其余先进先出」：加载更多时页面请求不能被一堆
// 慢封面挡在后面，否则列表要等封面队列清空才会返回。
func (channel *browserChannel) pendingRequestsLimit(limit int) []browserChannelRequest {
	channel.mu.Lock()
	defer channel.mu.Unlock()
	jobs := make([]*browserChannelJob, 0, len(channel.pending))
	for _, job := range channel.pending {
		if job.dispatched {
			continue
		}
		jobs = append(jobs, job)
	}
	sort.Slice(jobs, func(i, j int) bool {
		if jobs[i].document != jobs[j].document {
			return jobs[i].document
		}
		return jobs[i].sequence < jobs[j].sequence
	})
	if limit > 0 && len(jobs) > limit {
		jobs = jobs[:limit]
	}
	result := make([]browserChannelRequest, 0, len(jobs))
	for _, job := range jobs {
		job.dispatched = true
		if job.ready != nil {
			close(job.ready)
		}
		result = append(result, job.request)
	}
	return result
}

func (channel *browserChannel) complete(id string, result browserChannelResult) bool {
	channel.mu.Lock()
	job := channel.pending[id]
	if job == nil {
		channel.mu.Unlock()
		return false
	}
	delete(channel.pending, id)
	channel.mu.Unlock()
	channel.handleChallenge(job.request.Document, result.Status, result.Headers, result.Body, result.Error)

	select {
	case job.done <- result:
	default:
	}
	return true
}

// roundTrip 在遇到 Cloudflare 挑战时等待浏览器侧自动续期凭证并重放一次请求，
// 避免加载更多因偶发凭证过期直接失败。
func (channel *browserChannel) roundTrip(ctx context.Context, input HTTPRequest) (HTTPResponse, bool, error) {
	response, handled, err := channel.roundTripOnce(ctx, input)
	// 仅页面文档请求需要自动续期重放；图片挑战由封面下载侧单独重试，
	// 避免一张图片被拒连带触发多次首页重载。
	if !handled || err != nil || !isBrowserDocumentRequest(input) ||
		!isBrowserChallengeResponse(response.Status, response.Header, response.Body) {
		return response, handled, err
	}
	select {
	case <-ctx.Done():
		return HTTPResponse{}, true, ctx.Err()
	case <-time.After(1200 * time.Millisecond):
	}
	if !channel.status().Active {
		return HTTPResponse{}, true, errors.New("站点访问凭证已失效，请重新完成站点验证")
	}
	return channel.roundTripOnce(ctx, input)
}

func (channel *browserChannel) roundTripOnce(ctx context.Context, input HTTPRequest) (HTTPResponse, bool, error) {
	if channel == nil || !channel.shouldRoute(input.URL) {
		return HTTPResponse{}, false, nil
	}
	timeout := input.Timeout
	if timeout <= 0 || timeout > 45*time.Second {
		timeout = 45 * time.Second
	}
	document := isBrowserDocumentRequest(input)
	channel.mu.Lock()
	channel.nextID++
	channel.nextSeq++
	id := fmt.Sprintf("bc-%d", channel.nextID)
	job := &browserChannelJob{
		request: browserChannelRequest{
			ID:        id,
			Method:    normalizeBrowserHTTPMethod(input.Method),
			URL:       input.URL,
			Headers:   input.Header,
			Body:      base64.StdEncoding.EncodeToString(input.Body),
			Document:  document,
			TimeoutMS: int(timeout / time.Millisecond),
		},
		done:     make(chan browserChannelResult, 1),
		ready:    make(chan struct{}),
		document: document,
		sequence: channel.nextSeq,
	}
	channel.pending[id] = job
	channel.mu.Unlock()
	// 排队等待浏览器领取的时间不计入单次请求超时：加载更多时封面请求会成批
	// 入队，若从入队就开始计时，排在后面的封面还没执行就已超时，表现为后续封面空白。
	select {
	case <-job.ready:
	case <-ctx.Done():
		channel.mu.Lock()
		delete(channel.pending, id)
		channel.mu.Unlock()
		return HTTPResponse{}, true, ctx.Err()
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case result := <-job.done:
		channel.mu.Lock()
		delete(channel.pending, id)
		channel.mu.Unlock()
		if result.Error != "" {
			return HTTPResponse{}, true, errors.New(result.Error)
		}
		body, err := base64.StdEncoding.DecodeString(result.Body)
		if err != nil {
			return HTTPResponse{}, true, fmt.Errorf("浏览器响应解码失败：%w", err)
		}
		limit := input.Limit
		if limit <= 0 {
			limit = 4 << 20
		}
		oversized := int64(len(body)) > limit
		if oversized {
			body = body[:limit]
		}
		response := HTTPResponse{
			Status:    result.Status,
			Header:    result.Headers,
			Body:      body,
			URL:       result.URL,
			Oversized: oversized,
		}
		channel.handleChallenge(job.request.Document, result.Status, result.Headers, result.Body, result.Error)
		return response, true, nil
	case <-ctx.Done():
		channel.mu.Lock()
		delete(channel.pending, id)
		channel.mu.Unlock()
		return HTTPResponse{}, true, ctx.Err()
	case <-timer.C:
		channel.mu.Lock()
		delete(channel.pending, id)
		channel.mu.Unlock()
		return HTTPResponse{}, true, errors.New("浏览器会话响应超时，请重新完成站点验证")
	}
}

func browserChannelResponseJSON(result browserChannelResult) string {
	raw, _ := json.Marshal(result)
	return string(raw)
}
