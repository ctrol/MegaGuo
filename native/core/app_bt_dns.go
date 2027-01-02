package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// 国内运营商 DNS 对 bt 常用域名经常返回污染地址（指向无关 CDN/社交站点），
// 导致 DHT 路由表始终为空、tracker 域名不可达。这里在运行时通过国内可访问的
// DoH 解析真实 IPv4，配合静态 IP 兜底，绕开系统 DNS 污染。
var btDoHEndpoints = []string{
	"https://dns.alidns.com/resolve?name=%s&type=1",
	"https://doh.pub/dns-query?name=%s&type=A",
}

var btDoHHTTPClient = &http.Client{Timeout: 1600 * time.Millisecond}

type btDNSCacheEntry struct {
	ips []string
	at  time.Time
}

var btDNSCache = struct {
	sync.Mutex
	entries map[string]btDNSCacheEntry
}{entries: map[string]btDNSCacheEntry{}}

const (
	btDNSCacheTTL      = 6 * time.Hour
	btDNSEmptyCacheTTL = 5 * time.Minute
)

func btParseDoHAnswers(body []byte) []string {
	var payload struct {
		Answer []struct {
			Type int    `json:"type"`
			Data string `json:"data"`
		} `json:"Answer"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, answer := range payload.Answer {
		if answer.Type != 1 {
			continue
		}
		value := strings.TrimSpace(answer.Data)
		ip := net.ParseIP(value)
		if ip == nil || ip.To4() == nil || seen[value] {
			continue
		}
		seen[value] = true
		out = append(out, value)
	}
	return out
}

func btDoHQuery(ctx context.Context, endpointTemplate, host string) []string {
	target := fmt.Sprintf(endpointTemplate, url.QueryEscape(host))
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil
	}
	request.Header.Set("Accept", "application/dns-json")
	response, err := btDoHHTTPClient.Do(request)
	if err != nil {
		return nil
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, 64<<10))
	if err != nil {
		return nil
	}
	return btParseDoHAnswers(body)
}

func btResolveDoHIPv4(host string) []string {
	host = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if host == "" {
		return nil
	}
	if ip := net.ParseIP(host); ip != nil && ip.To4() != nil {
		return []string{ip.String()}
	}
	btDNSCache.Lock()
	if entry, ok := btDNSCache.entries[host]; ok {
		ttl := btDNSCacheTTL
		if len(entry.ips) == 0 {
			ttl = btDNSEmptyCacheTTL
		}
		if time.Since(entry.at) < ttl {
			ips := append([]string(nil), entry.ips...)
			btDNSCache.Unlock()
			return ips
		}
	}
	btDNSCache.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 1600*time.Millisecond)
	defer cancel()
	seen := map[string]bool{}
	var ips []string
	for _, endpoint := range btDoHEndpoints {
		if ctx.Err() != nil {
			break
		}
		for _, ip := range btDoHQuery(ctx, endpoint, host) {
			if !seen[ip] {
				seen[ip] = true
				ips = append(ips, ip)
			}
		}
	}
	btDNSCache.Lock()
	btDNSCache.entries[host] = btDNSCacheEntry{ips: append([]string(nil), ips...), at: time.Now()}
	btDNSCache.Unlock()
	return ips
}

func btResolvedBootstrapHostPorts() []string {
	seen := map[string]bool{}
	var hostPorts []string
	for _, hostPort := range btBootstrapHostPorts {
		host, _, err := net.SplitHostPort(hostPort)
		if err != nil || net.ParseIP(host) != nil || seen[host] {
			continue
		}
		seen[host] = true
		hostPorts = append(hostPorts, hostPort)
	}
	results := make([][]string, len(hostPorts))
	var wg sync.WaitGroup
	for index, hostPort := range hostPorts {
		wg.Add(1)
		go func(slot int, value string) {
			defer wg.Done()
			host, port, err := net.SplitHostPort(value)
			if err != nil {
				return
			}
			for _, ip := range btResolveDoHIPv4(host) {
				results[slot] = append(results[slot], net.JoinHostPort(ip, port))
			}
		}(index, hostPort)
	}
	wg.Wait()
	var out []string
	for _, list := range results {
		out = append(out, list...)
	}
	return out
}

// btTrackerDialContext 为 HTTP/HTTPS tracker 提供 DoH 解析后的 IP 直连拨号，
// 同时保留 URL 中的域名用于 Host 头与 TLS SNI；解析失败时回退系统 DNS。
func btTrackerDialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}
	if ip := net.ParseIP(host); ip != nil {
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}
	ips := btResolveDoHIPv4(host)
	if len(ips) == 0 {
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}
	var lastErr error
	for _, ip := range ips {
		if ctx.Err() != nil {
			break
		}
		conn, err := (&net.Dialer{}).DialContext(ctx, network, net.JoinHostPort(ip, port))
		if err == nil {
			return conn, nil
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = errors.New("没有可用的 tracker 地址")
	}
	return nil, lastErr
}

// btResolveTrackerTiers 把各分组里的 UDP tracker 域名替换为 DoH 解析出的 IPv4 直连地址；
// HTTP/HTTPS 地址保留域名，交由 btTrackerDialContext 处理解析。
func btResolveTrackerTiers(tiers [][]string) [][]string {
	if len(tiers) == 0 {
		return tiers
	}
	hosts := map[string]bool{}
	parsedTiers := make([][]*url.URL, len(tiers))
	for tierIndex, tier := range tiers {
		parsed := make([]*url.URL, len(tier))
		for index, raw := range tier {
			u, err := url.Parse(strings.TrimSpace(raw))
			if err != nil || u.Host == "" {
				continue
			}
			parsed[index] = u
			host := u.Hostname()
			if host == "" || net.ParseIP(host) != nil {
				continue
			}
			scheme := strings.ToLower(u.Scheme)
			if scheme == "udp" || scheme == "udp4" || scheme == "udp6" {
				hosts[strings.ToLower(host)] = true
			}
		}
		parsedTiers[tierIndex] = parsed
	}
	resolved := make(map[string][]string, len(hosts))
	if len(hosts) > 0 {
		var mu sync.Mutex
		var wg sync.WaitGroup
		for host := range hosts {
			wg.Add(1)
			go func(name string) {
				defer wg.Done()
				ips := btResolveDoHIPv4(name)
				if len(ips) == 0 {
					return
				}
				mu.Lock()
				resolved[name] = ips
				mu.Unlock()
			}(host)
		}
		wg.Wait()
	}
	out := make([][]string, len(tiers))
	for tierIndex, tier := range tiers {
		list := make([]string, 0, len(tier))
		for index, raw := range tier {
			u := parsedTiers[tierIndex][index]
			if u == nil {
				list = append(list, raw)
				continue
			}
			scheme := strings.ToLower(u.Scheme)
			host := u.Hostname()
			if scheme != "udp" && scheme != "udp4" && scheme != "udp6" {
				list = append(list, raw)
				continue
			}
			if net.ParseIP(host) != nil {
				list = append(list, raw)
				continue
			}
			ips := resolved[strings.ToLower(host)]
			if len(ips) == 0 {
				list = append(list, raw)
				continue
			}
			copyURL := *u
			port := u.Port()
			if port == "" {
				port = "80"
			}
			copyURL.Host = net.JoinHostPort(ips[0], port)
			list = append(list, copyURL.String())
		}
		out[tierIndex] = list
	}
	return out
}
