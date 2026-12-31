import 'dart:async';
import 'dart:convert';
import 'dart:io';

import 'package:flutter/material.dart';
import 'package:shared_preferences/shared_preferences.dart';
import 'package:webview_flutter/webview_flutter.dart';

import 'app_language.dart';
import 'core_bridge.dart';
import 'diary_service.dart';
import 'source_modules.dart';

/// 为需要真实浏览器校验的模块（例如启用 Cloudflare 的站点）提供内置浏览器会话。
/// 用户完成一次人机验证后，模块请求由同一个 WebView 同源发出（Cookie、
/// User-Agent 与 TLS 指纹一致），再把响应回传给 Go 模块宿主解析。
/// 模块只需在 manifest 中声明 "browserSession": true 即可获得该能力。
final class BrowserSession {
  BrowserSession._();
  static final BrowserSession instance = BrowserSession._();

  static const _channelName = 'ModuleBrowserBridge';
  static const _verifiedKey = 'browserSession.verifiedModules';
  static final _native = NativeRepository();

  final visible = ValueNotifier<bool>(false);
  /// WebView 控制器创建/销毁时递增，通知常驻覆盖层重新挂载或卸载原生视图。
  final ValueNotifier<int> controllerChanged = ValueNotifier<int>(0);
  WebViewController? controller;
  Timer? _poll;
  bool _draining = false;
  bool _foreground = true;
  bool _restoring = false;
  int _generation = 0;
  int _inflight = 0;
  bool _active = false;
  String _label = 'SeedHub';
  String _moduleId = 'seedhub';
  String _home = 'https://www.seedhub.cc/';
  final Map<String, Completer<Map<String, dynamic>>> _waiting = {};
  Completer<void>? _loadCompleter;
  int _sequence = 0;
  void Function(String message)? _onMessage;

  // 封面图片请求的节流与限流退避：站点（Cloudflare）对同主机短时间大量
  // 图片请求会返回 HTTP 429。图片单独限制并发并保持启动间隔，一旦收到
  // 429 暂停后续封面派发并按指数退避恢复，避免越刷越慢、整批失败。
  static const _maxConcurrentImages = 2;
  static const _imageSpacing = Duration(milliseconds: 150);
  static const _imageBackoff = [
    Duration(milliseconds: 1500),
    Duration(milliseconds: 3000),
    Duration(milliseconds: 6000),
    Duration(milliseconds: 10000),
  ];
  final List<Map<String, dynamic>> _imageQueue = [];
  int _imageInflight = 0;
  DateTime? _lastImageStart;
  DateTime _imageNotBefore = DateTime.fromMillisecondsSinceEpoch(0);
  int _imageBackoffStep = 0;
  Timer? _imagePumpTimer;

  bool get active => _active;
  String get label => _label;

  static bool isVerificationError(String message) =>
      message.contains('站点要求浏览器验证') ||
      message.contains('浏览器验证') ||
      message.contains('站点验证') ||
      message.contains('访问凭证已失效') ||
      message.contains('Cloudflare');

  void setMessageHandler(void Function(String message)? handler) {
    _onMessage = handler;
  }

  Future<Map<String, dynamic>> status({String? command}) =>
      _native.browserChannelStatus(command: command);

  Future<SourceModule?> _resolveModule({
    SourceModule? module,
    String? sourceId,
  }) async {
    if (module != null) return module;
    List<SourceModule> modules;
    try {
      modules = await _native.modules();
    } catch (_) {
      return null;
    }
    for (final item in modules) {
      if (item.browserSession &&
          (sourceId == null || sourceId.isEmpty || item.id == sourceId)) {
        return item;
      }
    }
    return null;
  }

  String _moduleHost(SourceModule module) => module.hosts
      .map((item) => item.replaceFirst(RegExp(r'^\.'), '').trim())
      .firstWhere((item) => item.isNotEmpty, orElse: () => 'www.seedhub.cc');

  bool _selectModule(SourceModule module) {
    _label = module.name;
    _moduleId = module.id;
    final nextHome = 'https://${_moduleHost(module)}/';
    if (_home == nextHome) return false;
    _home = nextHome;
    _dropController();
    return true;
  }

  /// 释放当前 WebView：递增代次让旧的页面回调失效，并断开 Go 浏览器通道。
  void _dropController() {
    _generation++;
    controller = null;
    detach();
    controllerChanged.value++;
  }

  WebViewController _openController() {
    controller ??= _createController();
    controllerChanged.value++;
    return controller!;
  }

  /// 进入后台时释放常驻 WebView，降低后台内存占用；站点 Cookie 保存在
  /// WKWebView 的持久化数据存储中，回到前台会由 [restore] 自动重建会话。
  void suspend() {
    if (controller == null) return;
    _dropController();
  }

  Future<List<String>> _verifiedModuleIds() async {
    try {
      final prefs = await SharedPreferences.getInstance();
      return prefs.getStringList(_verifiedKey) ?? const <String>[];
    } catch (_) {
      return const <String>[];
    }
  }

  Future<void> _rememberVerified() async {
    try {
      final prefs = await SharedPreferences.getInstance();
      final ids = prefs.getStringList(_verifiedKey) ?? const <String>[];
      final next = [
        for (final id in ids)
          if (id != _moduleId) id,
        _moduleId,
      ];
      await prefs.setStringList(_verifiedKey, next);
    } catch (_) {}
  }

  /// 持久化 Cookie 中仍保留站点访问凭证（如 Cloudflare cf_clearance）时视为
  /// 曾经验证过，用于升级后首次启动或偏好记录缺失时自动恢复。
  Future<bool> _hasClearance(SourceModule module) async {
    try {
      final host = _moduleHost(module);
      if (host.isEmpty) return false;
      final cookies = await WebViewCookieManager().getCookies(
        domain: Uri.parse('https://$host/'),
      );
      return cookies.any(
        (cookie) => cookie.name.toLowerCase().contains('clearance'),
      );
    } catch (_) {
      return false;
    }
  }

  /// 应用启动或回到前台时自动恢复上次通过站点验证的浏览器会话：
  /// 凭证仍有效时静默完成激活，无需用户每次进入模块重新点“站点验证”；
  /// 若站点要求再次人机验证，则保持未激活状态并等待用户从提示入口处理。
  Future<void> restore() async {
    if (!Platform.isIOS && !Platform.isAndroid) return;
    if (_active || _restoring || !_foreground) return;
    if (controller != null) {
      // 正在展示验证页时不要打断用户操作；后台重建后的会话则尝试刷新首页续期。
      if (visible.value) return;
      await _refreshSession(controller!);
      return;
    }
    _restoring = true;
    try {
      final ids = await _verifiedModuleIds();
      List<SourceModule> modules;
      try {
        modules = await _native.modules();
      } catch (_) {
        return;
      }
      SourceModule? target;
      for (final id in ids.reversed) {
        for (final item in modules) {
          if (item.id == id && item.browserSession) {
            target = item;
            break;
          }
        }
        if (target != null) break;
      }
      if (target == null) {
        for (final item in modules) {
          if (item.browserSession && await _hasClearance(item)) {
            target = item;
            break;
          }
        }
      }
      if (target == null) return;
      _selectModule(target);
      if (controller != null) return;
      _openController();
    } catch (_) {
      // 自动恢复失败不影响正常使用，用户仍可从“站点验证”入口手动恢复。
    } finally {
      _restoring = false;
    }
  }

  Future<bool> show({SourceModule? module, String? sourceId}) async {
    final resolved = await _resolveModule(module: module, sourceId: sourceId);
    if (resolved == null) return false;
    _selectModule(resolved);
    if (controller == null) {
      _openController();
      visible.value = true;
      return true;
    }
    visible.value = true;
    final web = controller!;
    // 会话曾被停用（过期/后台释放后重建失败）时，先自动刷新首页尝试续期，
    // 成功则直接可用，失败再展示页面供用户完成验证。
    if (!_active && await _refreshSession(web)) return true;
    try {
      final current = await web.currentUrl();
      if (current == null || !_sameOrigin(current, _home)) {
        await _loadHome(web);
      }
    } catch (_) {
      await _loadHome(web);
    }
    return true;
  }

  void hide() => visible.value = false;

  /// 应用进入后台（尤其开启后台播放保活）时暂停浏览器请求轮询，
  /// 避免后台持续执行 WebView JS 与跨桥调用推高内存、被系统终止。
  void setForeground(bool foreground) {
    if (_foreground == foreground) return;
    _foreground = foreground;
    if (!foreground) {
      _poll?.cancel();
      _poll = null;
      _imagePumpTimer?.cancel();
      _imagePumpTimer = null;
      // 正在验证时保留页面，其余情况进入后台即释放常驻 WebView 省内存。
      if (!visible.value) suspend();
    } else if (_active && controller != null && _poll == null) {
      _poll = Timer.periodic(
        const Duration(milliseconds: 180),
        (_) => _drain(),
      );
      _pumpImages();
      unawaited(_drain());
    }
  }

  void _startPolling() {
    _poll?.cancel();
    _poll = null;
    if (!_foreground) return;
    _poll = Timer.periodic(const Duration(milliseconds: 180), (_) => _drain());
    unawaited(_drain());
  }

  Future<void>? _homeLoading;

  Future<void> _loadHome(WebViewController web) {
    final running = _homeLoading;
    if (running != null) return running;
    final future = _loadHomeNow(web).whenComplete(() => _homeLoading = null);
    _homeLoading = future;
    return future;
  }

  Future<void> _loadHomeNow(WebViewController web) async {
    final waiter = Completer<void>();
    _loadCompleter = waiter;
    await web.loadRequest(Uri.parse(_home));
    await waiter.future.timeout(
      const Duration(seconds: 25),
      onTimeout: () {
        if (identical(_loadCompleter, waiter)) _loadCompleter = null;
      },
    );
  }

  WebViewController _createController() {
    final generation = _generation;
    final web = WebViewController();
    web.setJavaScriptMode(JavaScriptMode.unrestricted);
    web.addJavaScriptChannel(
      _channelName,
      onMessageReceived: (message) => _handleBridgeMessage(message.message),
    );
    web.setNavigationDelegate(
      NavigationDelegate(
        onPageFinished: (url) async {
          // 页面加载完成时 WebView 可能已被后台释放或切换了站点，忽略旧回调。
          if (generation != _generation) return;
          final title = _decodeString(
            await web
                .runJavaScriptReturningResult('document.title')
                .catchError((_) => '""'),
          ).toLowerCase();
          final waiter = _loadCompleter;
          _loadCompleter = null;
          if (waiter != null && !waiter.isCompleted) waiter.complete();
          if (title.contains('just a moment') || title.contains('请稍候')) {
            if (visible.value) _notify(tr('站点验证尚未完成，请稍候再试'));
            return;
          }
          if (generation != _generation) return;
          await attach(web);
        },
      ),
    );
    unawaited(web.loadRequest(Uri.parse(_home)));
    return web;
  }

  Future<void> attach(WebViewController web) async {
    if (!identical(web, controller)) return;
    final title = await _safeTitle(web);
    if (title.toLowerCase().contains('just a moment') ||
        title.contains('请稍候')) {
      if (visible.value) _notify(tr('站点验证尚未完成，请稍候再试'));
      return;
    }
    if (!identical(web, controller)) return;
    controller = web;
    await _native.browserChannelStatus(command: 'enable');
    _active = true;
    unawaited(_rememberVerified());
    _startPolling();
  }

  /// 尝试通过重新加载站点首页让浏览器自动续期访问凭证（Cookie）。
  /// 若页面仍停留在人机验证页，则返回 false 交由用户手动完成验证。
  Future<bool> _refreshSession(WebViewController web) async {
    if (!identical(web, controller)) return false;
    try {
      await _loadHome(web);
      if (!identical(web, controller)) return false;
      final title = (await _safeTitle(web)).toLowerCase();
      if (title.contains('just a moment') || title.contains('请稍候')) {
        return false;
      }
      await attach(web);
      return _active;
    } catch (_) {
      return false;
    }
  }

  void detach() {
    _poll?.cancel();
    _poll = null;
    _imagePumpTimer?.cancel();
    _imagePumpTimer = null;
    _active = false;
    final queued = List<Map<String, dynamic>>.of(_imageQueue);
    _imageQueue.clear();
    for (final request in queued) {
      final id = request['id'] as String?;
      if (id == null) continue;
      unawaited(
        _native
            .browserFetchComplete(id, {'error': '浏览器会话已断开'})
            .catchError((_) => false),
      );
    }
    for (final entry in _waiting.values) {
      if (!entry.isCompleted) {
        entry.completeError('浏览器会话已断开');
      }
    }
    _waiting.clear();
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

  void _handleBridgeMessage(String raw) {
    final decoded = _decodeResult(raw);
    if (decoded == null) return;
    final id = decoded['id'] as String?;
    if (id == null) return;
    final completer = _waiting.remove(id);
    if (completer != null && !completer.isCompleted) {
      completer.complete(decoded);
    }
  }

  static const _maxConcurrentFetches = 4;

  static bool _acceptsImage(Map<String, dynamic> request) {
    final raw = request['headers'];
    if (raw is! Map) return false;
    for (final entry in raw.entries) {
      if (entry.key is String &&
          (entry.key as String).toLowerCase() == 'accept' &&
          entry.value is String) {
        return (entry.value as String).toLowerCase().contains('image/');
      }
    }
    return false;
  }

  bool _isImageRequest(Map<String, dynamic> request) {
    final url = request['url'] as String? ?? '';
    if (url.isEmpty || !_sameOrigin(_home, url)) return false;
    return _acceptsImage(request);
  }

  /// 持续填补空闲并发槽位：每完成一个请求立刻向宿主领取下一个待处理请求。
  /// 页面请求直接执行；封面图片进入独立的节流队列，避免同时发出大量图片
  /// 请求触发站点 429 限流。
  Future<void> _drain() async {
    if (_draining || !_active || !_foreground || controller == null) return;
    _draining = true;
    try {
      while (_active && _foreground && controller != null) {
        // 已领取但还在排队的图片也占名额，避免一次把整批封面领进 Dart 队列。
        final need = _maxConcurrentFetches - (_inflight + _imageQueue.length);
        if (need <= 0) break;
        final requests = await _native
            .browserFetchPending(limit: need)
            .timeout(const Duration(seconds: 5));
        if (requests.isEmpty) break;
        for (final request in requests) {
          if (!_active || !_foreground || controller == null) break;
          if (_isImageRequest(request)) {
            _imageQueue.add(request);
          } else {
            _startRequest(request);
          }
        }
        _pumpImages();
      }
    } catch (_) {
      // 下一次轮询会继续处理未完成的请求。
    } finally {
      _draining = false;
    }
  }

  void _startRequest(Map<String, dynamic> request, {bool image = false}) {
    _inflight++;
    unawaited(
      _execute(request).catchError((_) {}).whenComplete(() {
        _inflight--;
        if (image) {
          _imageInflight--;
          if (_active && _foreground) _pumpImages();
        }
        if (_active && _foreground) unawaited(_drain());
      }),
    );
  }

  /// 按「图片并发上限 + 最小启动间隔 + 429 冷却窗口」派发排队中的封面请求。
  void _pumpImages() {
    _imagePumpTimer?.cancel();
    _imagePumpTimer = null;
    if (!_active || !_foreground || controller == null) return;
    while (_imageQueue.isNotEmpty && _imageInflight < _maxConcurrentImages) {
      final now = DateTime.now();
      var readyAt = _imageNotBefore.isAfter(now) ? _imageNotBefore : now;
      final last = _lastImageStart;
      if (last != null) {
        final spaced = last.add(_imageSpacing);
        if (spaced.isAfter(readyAt)) readyAt = spaced;
      }
      if (readyAt.isAfter(now)) {
        _imagePumpTimer = Timer(readyAt.difference(now), _pumpImages);
        return;
      }
      final request = _imageQueue.removeAt(0);
      _imageInflight++;
      _lastImageStart = now;
      _startRequest(request, image: true);
    }
  }

  /// 收到 429 后暂停后续封面请求，并按指数退避逐步放宽；冷却期外的重复
  /// 429 不会重复刷日志。
  void _noteImageRateLimited() {
    final now = DateTime.now();
    final wasCooling = _imageNotBefore.isAfter(now);
    final step = _imageBackoffStep.clamp(0, _imageBackoff.length - 1);
    final delay = _imageBackoff[step];
    _imageBackoffStep = (step + 1).clamp(0, _imageBackoff.length - 1);
    final until = now.add(delay);
    if (until.isAfter(_imageNotBefore)) _imageNotBefore = until;
    if (!wasCooling) {
      DiaryService.add(
        '[Browser] 封面请求触发站点限流（HTTP 429），暂停 ${delay.inMilliseconds}ms 后继续',
        level: 'warning',
        event: 'browser.fetch',
      );
    }
  }

  Future<void> _execute(Map<String, dynamic> request) async {
    final web = controller;
    if (web == null) return;
    final id = request['id'] as String?;
    if (id == null) return;
    final method = (request['method'] as String? ?? '').trim().toUpperCase();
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
    final jsId = 'js-${++_sequence}';
    final completer = Completer<Map<String, dynamic>>();
    _waiting[jsId] = completer;
    final timeoutMs = ((request['timeoutMs'] as num?)?.toInt() ?? 45000).clamp(
      3000,
      90000,
    );
    try {
      final document = request['document'] as bool? ?? false;
      // WebView 在主线程繁忙或页面正在导航时，currentUrl/runJavaScript 可能长时间
      // 不返回；不设上限会让并发槽位被永久占住，后面的封面全部排队不加载。
      final current = await web
          .currentUrl()
          .catchError((_) => null)
          .timeout(const Duration(seconds: 5), onTimeout: () => null);
      // 图片等子资源请求不要因为当前页与目标 URL 主机不同而重载首页：
      // 一次 25 秒的首页重载会阻塞后续所有封面下载。
      if (current == null ||
          current == 'about:blank' ||
          (document && !_sameOrigin(current, url))) {
        await _loadHome(web);
      }
      final acceptHeader = headers.entries
          .firstWhere(
            (entry) => entry.key.toLowerCase() == 'accept',
            orElse: () => const MapEntry('', ''),
          )
          .value
          .toLowerCase();
      // 同源图片优先走浏览器原生 <img> 加载并缩图回传：原生图片请求带完整
      // Sec-Fetch-Dest: image 特征，比 fetch 更容易通过 Cloudflare，且缩图后
      // base64 体积可控，避免大图跨 JSChannel 回传超时。
      final imagePreview =
          acceptHeader.contains('image/') && _sameOrigin(_home, url);
      final js = buildFetchScript(
        id: jsId,
        method: method,
        url: url,
        headers: headers,
        body: request['body'] as String? ?? '',
        imagePreview: imagePreview,
        timeoutMs: timeoutMs,
      );
      await web.runJavaScript(js).timeout(const Duration(seconds: 8));
      // 与宿主侧超时对齐并留 3 秒余量；超时后主动取消 WebView 里挂起的
      // 图片/网络请求，避免被放弃的请求占满 WKWebView 同主机连接池，
      // 导致后续页面的封面一直排队不加载。
      final result = await completer.future.timeout(
        Duration(milliseconds: timeoutMs + 3000),
      );
      final status = (result['status'] as num?)?.toInt() ?? 0;
      final responseHeaders = <String, List<String>>{};
      final rawHeaders = result['headers'];
      if (rawHeaders is Map) {
        for (final entry in rawHeaders.entries) {
          if (entry.key is String && entry.value is String) {
            responseHeaders[entry.key as String] = [entry.value as String];
          }
        }
      }
      final body = result['body'] is String ? result['body'] as String : '';
      final isImage = acceptHeader.contains('image/');
      if (isImage) {
        if (status == 429) {
          _noteImageRateLimited();
        } else if (status == 200) {
          _imageBackoffStep = 0;
        }
      }
      if (status == 403 || status == 429) {
        // 封面 429 已有聚合的限流日志，不再逐张刷屏。
        if (!(isImage && status == 429)) {
          DiaryService.add(
            '[Browser] HTTP $status $method $url',
            level: 'warning',
            event: 'browser.fetch',
          );
        }
        // 单张图片被拒不代表整个浏览器会话失效，避免级联让后续目录请求退回普通 HTTP。
        if (!isImage) {
          String text = '';
          try {
            text = utf8.decode(base64Decode(body), allowMalformed: true);
          } catch (_) {}
          final mitigated = responseHeaders.entries.any(
            (entry) =>
                entry.key.toLowerCase() == 'cf-mitigated' &&
                entry.value.any(
                  (value) => value.toLowerCase().contains('challenge'),
                ),
          );
          if (mitigated ||
              text.toLowerCase().contains('just a moment') ||
              text.contains('请稍候')) {
            // Cloudflare 常会在重新加载首页时自动续期访问凭证；先尝试无感恢复，
            // 只有确实需要人工交互时才提示用户重新验证。应用在后台时不做重载。
            if (_foreground) {
              final recovered = await _refreshSession(web);
              if (!recovered) {
                detach();
                _notify(tr('{0} 访问凭证已失效，请重新完成站点验证', [_label]));
              }
            }
          }
        }
      }
      await _native
          .browserFetchComplete(id, {
            'status': status,
            'headers': responseHeaders,
            'body': body,
            'url': result['url'] is String ? result['url'] : url,
            if (result['error'] is String) 'error': result['error'],
          })
          .timeout(const Duration(seconds: 5));
    } catch (error) {
      unawaited(_cancelJs(web, jsId));
      DiaryService.add(
        '[Browser] 请求失败 $method $url: $error',
        level: 'error',
        event: 'browser.fetch',
      );
      await _native
          .browserFetchComplete(id, {'error': '$error'})
          .timeout(const Duration(seconds: 5));
    } finally {
      _waiting.remove(jsId);
    }
  }

  /// 通知页面取消仍在进行的图片/网络请求（页面内注册的 __mgCancel 回调）。
  Future<void> _cancelJs(WebViewController web, String jsId) async {
    try {
      await web
          .runJavaScript(
            "(function(){try{var f=window.__mgCancel&&window.__mgCancel['$jsId'];if(f)f();}catch(_){}return 'ok';})()",
          )
          .timeout(const Duration(seconds: 4));
    } catch (_) {}
  }

  static bool _sameOrigin(String current, String target) {
    final a = Uri.tryParse(current);
    final b = Uri.tryParse(target);
    if (a == null || b == null) return false;
    return a.scheme.toLowerCase() == b.scheme.toLowerCase() &&
        a.host.toLowerCase() == b.host.toLowerCase();
  }

  static String buildFetchScript({
    required String id,
    required String method,
    required String url,
    required Map<String, String> headers,
    required String body,
    bool imagePreview = false,
    int timeoutMs = 45000,
  }) {
    const forbidden = {
      'cookie',
      'user-agent',
      'host',
      'connection',
      'content-length',
      'accept-encoding',
      'origin',
      'referer',
    };
    // WKWebView 对空/非法 HTTP method 会抛 "Method is not a valid HTTP token"，
    // 模块未显式指定 method 时 Go 侧可能传入空串，这里统一回退为 GET。
    final normalizedMethod = method.trim().toUpperCase();
    final tokenPattern = r"^[A-Za-z0-9!#$%&'*+\-.^_`|~]+$";
    final safeMethod = RegExp(tokenPattern).hasMatch(normalizedMethod)
        ? normalizedMethod
        : 'GET';
    final headerToken = RegExp(tokenPattern);
    final safeHeaders = <String, String>{
      for (final entry in headers.entries)
        if (!forbidden.contains(entry.key.toLowerCase()) &&
            headerToken.hasMatch(entry.key.trim()) &&
            !entry.value.contains(RegExp(r'[\r\n\0]')))
          entry.key.trim(): entry.value,
    };
    final budget = timeoutMs <= 0 ? 45000 : timeoutMs;
    final config = jsonEncode({
      'id': id,
      'method': safeMethod,
      'url': url,
      'headers': safeHeaders,
      'body': body,
      'channel': _channelName,
      'image': imagePreview,
      'timeout': budget,
    });
    final imageScript = imagePreview
        ? r"""
      if (cfg.method === 'GET' && !aborted) {
        imageBody = await new Promise((resolve) => {
          const img = new Image();
          activeImage = img;
          let settled = false;
          let timer = null;
          const release = () => {
            try {
              img.onload = null;
              img.onerror = null;
              img.src = '';
            } catch (_) {}
            if (activeImage === img) activeImage = null;
          };
          const finish = (value) => {
            if (settled) return;
            settled = true;
            if (timer) clearTimeout(timer);
            stopImage = null;
            resolve(value);
          };
          stopImage = () => {
            release();
            finish('');
          };
          // 超时后把 img.src 清空，让 WebKit 真正中止该图片请求；只清 handler
          // 不会取消底层连接，慢站点的请求会一直占用连接池。
          timer = setTimeout(() => {
            release();
            finish('');
          }, 8000);
          img.onload = () => {
            try {
              const side = Math.max(img.naturalWidth || 1, img.naturalHeight || 1);
              const scale = Math.min(1, 480 / side);
              const w = Math.max(1, Math.round((img.naturalWidth || 1) * scale));
              const h = Math.max(1, Math.round((img.naturalHeight || 1) * scale));
              const canvas = document.createElement('canvas');
              canvas.width = w;
              canvas.height = h;
              canvas.getContext('2d').drawImage(img, 0, 0, w, h);
              const data = String(canvas.toDataURL('image/jpeg', 0.85).split(',')[1] || '');
              release();
              finish(data);
            } catch (_) {
              release();
              finish('');
            }
          };
          img.onerror = () => {
            release();
            finish('');
          };
          img.src = cfg.url;
        });
        if (imageBody) {
          window[cfg.channel].postMessage(JSON.stringify({
            id: cfg.id, status: 200,
            headers: {'Content-Type': 'image/jpeg'},
            body: imageBody, url: cfg.url
          }));
          return;
        }
      }
"""
        : '';
    // 同步返回普通字符串，异步 fetch 结果通过 JavaScriptChannel 回传，
    // 避免 WKWebView 无法序列化 Promise 导致 FWFEvaluateJavaScriptError。
    // 整个请求带 AbortController 与统一超时：超时或 App 主动取消时中止底层
    // 请求，避免挂起的 fetch/图片占满 WebView 连接池导致后续封面永远排队。
    return '''
(function () {
  const cfg = $config;
  window.__mgCancel = window.__mgCancel || {};
  (async () => {
    let activeImage = null;
    let stopImage = null;
    let aborted = false;
    const controller = new AbortController();
    const cancel = () => {
      aborted = true;
      if (stopImage) stopImage();
      if (activeImage) {
        try {
          activeImage.onload = null;
          activeImage.onerror = null;
          activeImage.src = '';
        } catch (_) {}
        activeImage = null;
      }
      try { controller.abort(); } catch (_) {}
    };
    window.__mgCancel[cfg.id] = cancel;
    const abortTimer = setTimeout(cancel, cfg.timeout);
    try {
      const init = { method: cfg.method, credentials: 'same-origin', headers: cfg.headers, signal: controller.signal };
      if (cfg.body && cfg.method !== 'GET' && cfg.method !== 'HEAD') {
        const bin = atob(cfg.body);
        const bytes = new Uint8Array(bin.length);
        for (let i = 0; i < bin.length; i++) bytes[i] = bin.charCodeAt(i);
        init.body = bytes;
      }
      let imageBody = '';
$imageScript
      if (aborted) throw new Error('aborted');
      const res = await fetch(cfg.url, init);
      const buf = new Uint8Array(await res.arrayBuffer());
      let raw = '';
      for (let i = 0; i < buf.length; i += 0x8000) {
        raw += String.fromCharCode.apply(null, buf.subarray(i, i + 0x8000));
      }
      const outHeaders = {};
      res.headers.forEach((value, key) => { outHeaders[key] = value; });
      window[cfg.channel].postMessage(JSON.stringify({
        id: cfg.id, status: res.status, headers: outHeaders,
        body: btoa(raw), url: res.url
      }));
    } catch (err) {
      try {
        window[cfg.channel].postMessage(JSON.stringify({ id: cfg.id, error: aborted ? 'aborted' : String(err) }));
      } catch (_) {}
    } finally {
      clearTimeout(abortTimer);
      if (window.__mgCancel && window.__mgCancel[cfg.id] === cancel) {
        try { delete window.__mgCancel[cfg.id]; } catch (_) { window.__mgCancel[cfg.id] = null; }
      }
    }
  })();
  return 'ok';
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
  static Widget overlay({required Widget child}) =>
      _BrowserSessionOverlay(child: child);
}

class _BrowserSessionOverlay extends StatelessWidget {
  const _BrowserSessionOverlay({required this.child});
  final Widget child;

  @override
  Widget build(BuildContext context) {
    final session = BrowserSession.instance;
    return ListenableBuilder(
      listenable: Listenable.merge([session.visible, session.controllerChanged]),
      child: child,
      builder: (context, child) {
        final shown = session.visible.value;
        final controller = session.controller;
        if (controller == null) return child!;
        return Stack(
          children: [
            child!,
            if (shown)
              _VerificationSheet(controller: controller, label: session.label)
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
  const _VerificationSheet({required this.controller, required this.label});
  final WebViewController controller;
  final String label;

  @override
  Widget build(BuildContext context) {
    final colors = Theme.of(context).colorScheme;
    return Scaffold(
      appBar: AppBar(
        title: Text(tr('{0} 站点验证', [label])),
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
              tr('完成一次站点验证后点“完成”返回，{0} 的分类、详情与下载将自动沿用本次会话凭证', [label]),
              style: TextStyle(color: colors.onSurfaceVariant, fontSize: 13),
            ),
          ),
          Expanded(child: WebViewWidget(controller: controller)),
        ],
      ),
    );
  }
}
