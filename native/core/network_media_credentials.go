package core

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"
)

type MediaCredentials struct {
	Cookie    string
	Origin    string
	Referer   string
	UserAgent string
	Expires   time.Time

	OmitFetchMetadata bool

	// fallback 在完整凭据被站点以 401/403 拒绝后置位，后续请求改用
	// 「仅 UA + 站点首页 Referer」的最小请求头重试，兼容部分 CDN 排斥
	// Cookie/Origin/跨域 Fetch Metadata 的情况。
	fallback atomic.Bool
}

type MediaCredentialsKey struct{}

func providerMediaContext(ctx context.Context, credentials *MediaCredentials) context.Context {
	return context.WithValue(ctx, MediaCredentialsKey{}, credentials)
}

func ProviderMediaOrigin(address *url.URL) string {
	if address == nil {
		return ""
	}
	scheme := strings.ToLower(address.Scheme)
	host := strings.ToLower(address.Host)
	if scheme == "https" && address.Port() == "443" || scheme == "http" && address.Port() == "80" {
		host = strings.TrimSuffix(host, ":"+address.Port())
	}
	return scheme + "://" + host
}

func providerMediaHostMatch(request *url.URL, origin string) bool {
	if request == nil || strings.TrimSpace(origin) == "" {
		return false
	}
	parsed, err := url.Parse(origin)
	if err != nil || parsed.Host == "" {
		return false
	}
	requestHost := strings.ToLower(request.Hostname())
	originHost := strings.ToLower(parsed.Hostname())
	if requestHost == "" || originHost == "" {
		return false
	}
	if requestHost == originHost {
		return true
	}
	// 站点经常在裸域与 www 子域之间跳转，凭据按同一站点匹配，避免因重定向
	// 导致同站媒体请求漏带 Cookie。
	return strings.TrimPrefix(requestHost, "www.") == strings.TrimPrefix(originHost, "www.")
}

func providerMediaRefererRoot(raw string) string {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return ""
	}
	return parsed.Scheme + "://" + parsed.Host + "/"
}

func (credentials *MediaCredentials) applyFallbackHeaders(request *http.Request) {
	request.Header.Del("Cookie")
	request.Header.Del("Origin")
	request.Header.Del("Sec-Fetch-Site")
	request.Header.Del("Sec-Fetch-Mode")
	request.Header.Del("Sec-Fetch-Dest")
	if root := providerMediaRefererRoot(credentials.Referer); root != "" {
		request.Header.Set("Referer", root)
	}
	if credentials.UserAgent != "" {
		request.Header.Set("User-Agent", credentials.UserAgent)
	}
}

func (credentials *MediaCredentials) cookieOrigin() string {
	if origin := strings.TrimSpace(credentials.Origin); origin != "" {
		return origin
	}
	if origin := ProviderMediaOrigin(mustURL(credentials.Referer)); origin != "" {
		return origin
	}
	return ""
}

func mustURL(raw string) *url.URL {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return nil
	}
	return parsed
}

func (credentials *MediaCredentials) apply(request *http.Request) error {
	request.Header.Del("Cookie")
	if credentials.fallback.Load() {
		if !credentials.Expires.IsZero() && !time.Now().Before(credentials.Expires) {
			return errors.New("播放凭证已过期，请重新解析播放")
		}
		credentials.applyFallbackHeaders(request)
		return nil
	}
	if credentials.OmitFetchMetadata {
		request.Header.Del("Sec-Fetch-Mode")
		request.Header.Del("Sec-Fetch-Dest")
	}
	if credentials.UserAgent != "" {
		request.Header.Set("User-Agent", credentials.UserAgent)
	}
	if credentials.Referer != "" {
		request.Header.Set("Referer", credentials.Referer)
		if address, err := url.Parse(credentials.Referer); err == nil {
			request.Header.Set("Origin", ProviderMediaOrigin(address))
		}
	}
	if providerMediaHostMatch(request.URL, credentials.cookieOrigin()) {
		if !credentials.Expires.IsZero() && !time.Now().Before(credentials.Expires) {
			return errors.New("播放凭证已过期，请重新解析播放")
		}
		request.Header.Set("Cookie", credentials.Cookie)
	}
	return nil
}

func (credentials *MediaCredentials) applyFallback(request *http.Request) {
	credentials.applyFallbackHeaders(request)
}

func (credentials *MediaCredentials) client(client *http.Client) *http.Client {
	scoped := *client
	scoped.Jar = nil
	previousRedirect := client.CheckRedirect
	scoped.CheckRedirect = func(request *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("媒体重定向过多")
		}
		if previousRedirect != nil {
			if err := previousRedirect(request, via); err != nil {
				return err
			}
		}
		return credentials.apply(request)
	}
	return &scoped
}
