import 'dart:async';
import 'dart:convert';

import 'package:flutter/material.dart';
import 'package:webview_flutter/webview_flutter.dart';

import 'app_language.dart';
import 'core_bridge.dart';

/// 为 SeedHub 这类启用 Cloudflare 浏览器校验的站点提供内置浏览器会话。
/// 用户完成一次人机验证后，模块请求由同一个 WebView 发出（同源 Cookie、
/// User-Agent 与 TLS 指纹一致），再把响应回传给 Go 模块宿主解析。
final class BrowserSession {
  BrowserSession._();
  static final BrowserSession instance = BrowserSession._();

  static const _home = 'https://www.seedhub.cc/';
  static final _native = NativeRepository();

  final visible = ValueNotifier<bool>(false);
  WebViewController? controller;
  Timer? _poll;
  bool _polling = false;
  bool _active = false;
  void Function(String message)? _onMessage;

  bool get active => _active;

  static bool isVerificationError(String message) =>
      message.contains('站点要求浏览器验证') ||
      message.contains('浏览器验证') ||
      message.contains('Cloudflare');

  void setMessageHandler(void Function(String message)? handler) {
    _onMessage = handler;
  }

  Future<Map<String, dynamic>> status({String? command}) =>
      _native.browserChannelStatus(command: command);

  Future<void> show() async {
    final created = controller == null;
    controller ??= _createController();
    visible.value = true;
    if (created) return;
    try {
      final current = await controller!.currentUrl();
      if (current == null || !current.contains('seedhub.cc')) {
        await controller!.loadRequest(Uri.parse(_home));
      }
    } catch (_) {
      await controller!.loadRequest(Uri.parse(_home));
    }
  }

  void hide() => visible.value = false;

  WebViewController _createController() {
    final web = WebViewController();
    web.setJavaScriptMode(JavaScriptMode.unrestricted);
    web.setNavigationDelegate(
      NavigationDelegate(
        onPageFinished: (url) async {
          final uri = Uri.tryParse(url);
          if (!(uri?.host.toLowerCase().endsWith('seedhub.cc') ?? false)) {
            return;
          }
          final title = await web
              .runJavaScriptReturningResult('document.title')
              .catchError((_) => '""');
          final text = _decodeString(title).toLowerCase();
          if (text.contains('just a moment') || text.contains('请稍候')) {
            return;
          }
          await attach(web);
        },
      ),
    );
    unawaited(web.loadRequest(Uri.parse(_home)));
    return web;
  }

  Future<void> attach(WebViewController web) async {
    final title = await _safeTitle(web);
    if (title.toLowerCase().contains('just a moment') ||
        title.contains('请稍候')) {
      _notify(tr('浏览器验证尚未完成，请稍候再试'));
      return;
    }
    controller = web;
    await _native.browserChannelStatus(command: 'enable');
    _active = true;
    _poll?.cancel();
    _poll = Timer.periodic(const Duration(milliseconds: 180), (_) => _tick());
  }

  void detach() {
    _poll?.cancel();
    _poll = null;
    _active = false;
    _native.browserChannelStatus(command: 'disable').catchError((_) {
      return <String, dynamic>{};
    });
  }

  void _notify(String message) => _onMessage?.call(message);

  Future<String> _safeTitle(WebViewController web) async {
    try {
      final raw = await web.runJavaScriptReturningResult('document.title');
      return _decodeString(raw);
    } catch (_) {
      return '';
    }
  }

  Future<void> _tick() async {
    if (_polling || !_active || controller == null) return;
    _polling = true;
    try {
      final requests = await _native.browserFetchPending();
      for (final request in requests) {
        if (!_active || controller == null) break;
        await _execute(request);
      }
    } catch (_) {
      // 下一次轮询会继续处理未完成的请求。
    } finally {
      _polling = false;
    }
  }

  Future<void> _execute(Map<String, dynamic> request) async {
    final web = controller;
    if (web == null) return;
    final id = request['id'] as String?;
    if (id == null) return;
    final method = (request['method'] as String? ?? 'GET').toUpperCase();
    final url = request['url'] as String? ?? '';
    if (url.isEmpty) {
      await _native.browserFetchComplete(id, {'error': '请求地址为空'});
      return;
    }
    final headers = <String, String>{};
    final rawHeaders = request['headers'];
    if (rawHeaders is Map) {
      for (final entry in rawHeaders.entries) {
        if (entry.key is String && entry.value is String) {
          headers[entry.key as String] = entry.value as String;
        }
      }
    }
    final js = _buildFetchScript(
      method: method,
      url: url,
      headers: headers,
      body: request['body'] as String? ?? '',
    );
    try {
      final raw = await web.runJavaScriptReturningResult(js);
      final result = _decodeResult(raw);
      if (result == null) {
        await _native.browserFetchComplete(id, {'error': '浏览器响应解析失败'});
        return;
      }
      final status = (result['status'] as num?)?.toInt() ?? 0;
      final headers = <String, List<String>>{};
      final rawHeaders = result['headers'];
      if (rawHeaders is Map) {
        for (final entry in rawHeaders.entries) {
          if (entry.key is String && entry.value is String) {
            headers[entry.key as String] = [entry.value as String];
          }
        }
      }
      final body = result['body'] is String ? result['body'] as String : '';
      if (status == 403 || status == 429) {
        String text = '';
        try {
          text = utf8.decode(base64Decode(body), allowMalformed: true);
        } catch (_) {}
        if (text.toLowerCase().contains('just a moment') ||
            text.contains('请稍候')) {
          detach();
          _notify(tr('SeedHub 验证已过期，请重新完成浏览器验证'));
        }
      }
      await _native.browserFetchComplete(id, {
        'status': status,
        'headers': headers,
        'body': body,
        'url': result['url'] is String ? result['url'] : url,
        if (result['error'] is String) 'error': result['error'],
      });
    } catch (error) {
      await _native.browserFetchComplete(id, {'error': '$error'});
    }
  }

  static String _buildFetchScript({
    required String method,
    required String url,
    required Map<String, String> headers,
    required String body,
  }) {
    const forbidden = {
      'cookie',
      'user-agent',
      'host',
      'connection',
      'content-length',
      'accept-encoding',
      'origin',
    };
    final safeHeaders = <String, String>{
      for (final entry in headers.entries)
        if (!forbidden.contains(entry.key.toLowerCase()))
          entry.key: entry.value,
    };
    final config = jsonEncode({
      'method': method,
      'url': url,
      'headers': safeHeaders,
      'body': body,
    });
    return '''
(async () => {
  const cfg = $config;
  try {
    const init = { method: cfg.method, credentials: 'same-origin', headers: cfg.headers };
    if (cfg.body && cfg.method !== 'GET' && cfg.method !== 'HEAD') {
      const bin = atob(cfg.body);
      const bytes = new Uint8Array(bin.length);
      for (let i = 0; i < bin.length; i++) bytes[i] = bin.charCodeAt(i);
      init.body = bytes;
    }
    const res = await fetch(cfg.url, init);
    const buf = new Uint8Array(await res.arrayBuffer());
    let raw = '';
    for (let i = 0; i < buf.length; i += 0x8000) {
      raw += String.fromCharCode.apply(null, buf.subarray(i, i + 0x8000));
    }
    const outHeaders = {};
    res.headers.forEach((value, key) => { outHeaders[key] = value; });
    return JSON.stringify({ status: res.status, headers: outHeaders, body: btoa(raw), url: res.url });
  } catch (err) {
    return JSON.stringify({ error: String(err) });
  }
})()
''';
  }

  static String _decodeString(Object? raw) {
    if (raw is! String) return '';
    try {
      final decoded = jsonDecode(raw);
      return decoded is String ? decoded : raw;
    } catch (_) {
      return raw;
    }
  }

  static Map<String, dynamic>? _decodeResult(Object? raw) {
    if (raw == null) return null;
    dynamic value = raw;
    for (var i = 0; i < 2; i++) {
      if (value is String) {
        try {
          value = jsonDecode(value);
        } catch (_) {
          return null;
        }
      }
    }
    return value is Map<String, dynamic> ? value : null;
  }

  /// 顶层常驻覆盖层：验证时显示完整 WebView，隐藏后以 1x1 透明视图保活会话。
  static Widget overlay({required Widget child}) => _BrowserSessionOverlay(
    child: child,
  );
}

class _BrowserSessionOverlay extends StatelessWidget {
  const _BrowserSessionOverlay({required this.child});
  final Widget child;

  @override
  Widget build(BuildContext context) {
    final session = BrowserSession.instance;
    return ValueListenableBuilder<bool>(
      valueListenable: session.visible,
      builder: (context, shown, _) {
        final controller = session.controller;
        if (controller == null) return child;
        return Stack(
          children: [
            child,
            if (shown)
              _VerificationSheet(controller: controller)
            else
              Positioned(
                width: 1,
                height: 1,
                child: IgnorePointer(
                  child: Opacity(
                    opacity: 0.01,
                    child: WebViewWidget(controller: controller),
                  ),
                ),
              ),
          ],
        );
      },
    );
  }
}

class _VerificationSheet extends StatelessWidget {
  const _VerificationSheet({required this.controller});
  final WebViewController controller;

  @override
  Widget build(BuildContext context) {
    final colors = Theme.of(context).colorScheme;
    return Scaffold(
      appBar: AppBar(
        title: Text(tr('SeedHub 浏览器验证')),
        leading: IconButton(
          icon: const Icon(Icons.arrow_back_rounded),
          onPressed: () => BrowserSession.instance.hide(),
        ),
        actions: [
          TextButton(
            onPressed: () => BrowserSession.instance.hide(),
            child: Text(tr('完成')),
          ),
        ],
      ),
      body: Column(
        children: [
          Container(
            width: double.infinity,
            padding: const EdgeInsets.symmetric(horizontal: 16, vertical: 10),
            color: colors.surfaceContainerLow,
            child: Text(
              tr(
                '完成一次浏览器验证后点“完成”返回，SeedHub 的分类、详情与下载将自动沿用本次会话',
              ),
              style: TextStyle(color: colors.onSurfaceVariant, fontSize: 13),
            ),
          ),
          Expanded(child: WebViewWidget(controller: controller)),
        ],
      ),
    );
  }
}
