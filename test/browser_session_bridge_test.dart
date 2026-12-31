import 'package:flutter_test/flutter_test.dart';
import 'package:duanju_app/browser_session.dart';

void main() {
  test('浏览器会话脚本同步返回并通过 JavaScriptChannel 回传异步结果', () {
    final script = BrowserSession.buildFetchScript(
      id: 'js-1',
      method: 'GET',
      url: 'https://www.seedhub.cc/',
      headers: const {'Cookie': 'secret', 'Accept': 'text/html'},
      body: '',
    );
    expect(script, contains("return 'ok';"));
    expect(script, contains('window[cfg.channel].postMessage'));
    expect(script, contains('credentials: \'same-origin\''));
    expect(script, isNot(contains('secret')));
    expect(script, contains('Accept'));
    expect(script, isNot(contains('async () => {' + '\n  return')));
  });

  test('POST 请求将 base64 内容解码为字节数组', () {
    final script = BrowserSession.buildFetchScript(
      id: 'js-2',
      method: 'POST',
      url: 'https://www.seedhub.cc/api',
      headers: const {},
      body: 'eyJhIjoxfQ==',
    );
    expect(script, contains('atob(cfg.body)'));
    expect(script, contains('new Uint8Array(bin.length)'));
  });
}
