package core

import (
	"net/http"
	"testing"
)

func TestIsScriptCookieChallengeRecognizesBitbaHandshake(t *testing.T) {
	body := []byte(`<!doctype html><html><body><p id="m">正在加载…</p><script>(function(){sessionStorage.setItem("bhr",1);fetch("/hb",{method:"POST"});setTimeout(function(){location.reload()},100)})()</script></body></html>`)
	header := http.Header{"Content-Type": {"text/html"}}
	if !isScriptCookieChallenge(429, header, body) {
		t.Fatal("应识别 429 的脚本换 Cookie 校验页")
	}
	if isScriptCookieChallenge(429, header, []byte("Too Many Requests")) {
		t.Fatal("普通 429 限流不应被当成校验页")
	}
	if isScriptCookieChallenge(429, header, []byte(`<html><script>sessionStorage.location.reload</script>`+" padding"+string(make([]byte, 20000)))) {
		t.Fatal("超大响应不应被当成校验页")
	}
	if isScriptCookieChallenge(200, header, body) {
		t.Fatal("仅 429/403 才按校验页处理")
	}
	if isScriptCookieChallenge(429, http.Header{"Content-Type": {"application/json"}}, body) {
		t.Fatal("非 HTML 响应不应被当成校验页")
	}
}
