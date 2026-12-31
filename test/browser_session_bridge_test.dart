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
    expect(
      script,
      isNot(
        contains(
          'async () => {'
          '\n  return',
        ),
      ),
    );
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

  test('空或非法 HTTP method 回退 GET，非法请求头被剔除', () {
    final script = BrowserSession.buildFetchScript(
      id: 'js-3',
      method: '',
      url: 'https://www.seedhub.cc/',
      headers: const {
        'Accept': 'text/html',
        'Bad Header': 'x',
        'X-Broken': 'a\nb',
      },
      body: '',
    );
    expect(script, contains('"method":"GET"'));
    expect(script, contains('Accept'));
    expect(script, isNot(contains('Bad Header')));
    expect(script, isNot(contains('X-Broken')));
  });

  test('浏览器自动管理的 Referer 请求头不手动注入', () {
    final script = BrowserSession.buildFetchScript(
      id: 'js-4',
      method: 'GET',
      url: 'https://www.seedhub.cc/uploads/poster.jpg',
      headers: const {
        'Referer': 'https://www.seedhub.cc/',
        'Accept': 'image/webp,image/jpeg',
      },
      body: '',
    );
    expect(script, isNot(contains('Referer')));
    expect(script, contains('image/webp,image/jpeg'));
  });

  test('同源图片预览走原生 img 加载并缩图回传', () {
    final script = BrowserSession.buildFetchScript(
      id: 'js-5',
      method: 'GET',
      url: 'https://www.seedhub.cc/uploads/poster.jpg',
      headers: const {'Accept': 'image/webp,image/jpeg'},
      body: '',
      imagePreview: true,
      timeoutMs: 20000,
    );
    expect(script, contains('"image":true'));
    expect(script, contains('new Image()'));
    expect(script, contains("toDataURL('image/jpeg', 0.85)"));
    expect(script, contains('}, 8000)'));
    expect(script, contains('img.src = \'\';'));
    expect(script, contains('const res = await fetch(cfg.url, init)'));
    expect(script, contains('new AbortController()'));
    expect(script, contains('window.__mgCancel'));
    expect(script, contains('signal: controller.signal'));
    expect(script, contains('"timeout":20000'));

    final plain = BrowserSession.buildFetchScript(
      id: 'js-6',
      method: 'GET',
      url: 'https://www.seedhub.cc/',
      headers: const {'Accept': 'text/html'},
      body: '',
    );
    expect(plain, contains('"image":false'));
    expect(plain, isNot(contains('new Image()')));
  });

  test('站点验证类错误识别覆盖新旧文案', () {
    expect(
      BrowserSession.isVerificationError(
        'SeedHub HTTP 403：站点访问凭证已失效，请在「模块」中打开站点验证后重试',
      ),
      isTrue,
    );
    expect(
      BrowserSession.isVerificationError('SeedHub HTTP 403：站点要求浏览器验证'),
      isTrue,
    );
    expect(
      BrowserSession.isVerificationError('SeedHub HTTP 500：站点返回异常状态'),
      isFalse,
    );
  });
}
