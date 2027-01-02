package core

import (
	"bufio"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/dialer"
	"golang.org/x/net/proxy"
)

// btHTTPConnectDialer 让 BT 的 TCP peer 与 tracker 连接穿过 HTTP CONNECT 代理。
type btHTTPConnectDialer struct {
	proxy *url.URL
}

var _ dialer.T = (*btHTTPConnectDialer)(nil)

func (d *btHTTPConnectDialer) DialerNetwork() string { return "tcp" }

func (d *btHTTPConnectDialer) Dial(ctx context.Context, addr string) (net.Conn, error) {
	proxyHost := d.proxy.Host
	if d.proxy.Port() == "" {
		port := "80"
		if strings.EqualFold(d.proxy.Scheme, "https") {
			port = "443"
		}
		proxyHost = net.JoinHostPort(d.proxy.Hostname(), port)
	}
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", proxyHost)
	if err != nil {
		return nil, err
	}
	request := &http.Request{
		Method: http.MethodConnect,
		URL:    &url.URL{Opaque: addr},
		Host:   addr,
		Header: make(http.Header),
	}
	if user := d.proxy.User; user != nil {
		password, _ := user.Password()
		credentials := user.Username() + ":" + password
		request.Header.Set("Proxy-Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(credentials)))
	}
	if err := request.Write(conn); err != nil {
		_ = conn.Close()
		return nil, err
	}
	response, err := http.ReadResponse(bufio.NewReader(conn), request)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	if response.StatusCode != http.StatusOK {
		_ = conn.Close()
		return nil, fmt.Errorf("代理 CONNECT 失败：%s", strconv.Itoa(response.StatusCode))
	}
	return conn, nil
}

// btSocks5Dialer 从 SOCKS5 代理地址构造带认证的 torrent 拨号器。
func btSocks5Dialer(proxyURL *url.URL) (dialer.T, error) {
	address := proxyURL.Host
	if proxyURL.Port() == "" {
		address = net.JoinHostPort(proxyURL.Hostname(), "1080")
	}
	var auth *proxy.Auth
	if proxyURL.User != nil {
		password, _ := proxyURL.User.Password()
		auth = &proxy.Auth{User: proxyURL.User.Username(), Password: password}
	}
	if _, err := proxy.SOCKS5("tcp", address, auth, proxy.Direct); err != nil {
		return nil, err
	}
	return dialer.NewSocks5(address, auth), nil
}

// btProxyConfig 配置 BT 客户端的代理出站。策略是「发现走代理、传输走直连」：
// tracker 公告经过代理保证在受限网络下也能发现 peer，而 BT 的大流量 peer
// 数据（TCP + uTP）始终直连——穿代理的传输速度会被代理质量限制住，是磁力
// 播放卡慢的主因。DHT 本身是 UDP，始终直连。
func btProxyConfig(config *torrent.ClientConfig, proxyURL *url.URL) (torrent.Dialer, error) {
	if proxyURL == nil {
		return nil, nil
	}
	scheme := strings.ToLower(proxyURL.Scheme)
	switch scheme {
	case "socks5", "socks5h":
		d, err := btSocks5Dialer(proxyURL)
		if err != nil {
			return nil, err
		}
		config.TrackerDialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			if strings.HasPrefix(network, "udp") {
				// SOCKS5 拨号器不支持 UDP ASSOCIATE，UDP tracker 直连。
				return (&net.Dialer{}).DialContext(ctx, network, addr)
			}
			return d.Dial(ctx, addr)
		}
		return d, nil
	case "http", "https":
		config.HTTPProxy = http.ProxyURL(proxyURL)
		d := &btHTTPConnectDialer{proxy: proxyURL}
		config.TrackerDialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			if strings.HasPrefix(network, "udp") {
				return nil, errors.New("HTTP 代理不支持 UDP tracker")
			}
			return d.Dial(ctx, addr)
		}
		return nil, nil
	default:
		return nil, fmt.Errorf("BT 不支持 %s 代理", scheme)
	}
}
