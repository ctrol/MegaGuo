import 'dart:async';

import 'package:flutter/foundation.dart';
import 'package:flutter/services.dart';

/// iOS 升级包下载与唤起侧载工具安装的通道，与 Runner/IpaUpdater.swift 对应。
class IosUpdaterProgress {
  const IosUpdaterProgress({
    required this.received,
    required this.expected,
    required this.percent,
  });

  final int received;
  final int expected;

  /// -1 表示服务器未返回总长度。
  final double percent;
}

class IosUpdater {
  IosUpdater._();

  static final instance = IosUpdater._();
  static const MethodChannel _channel = MethodChannel('duanju/ipa_update');

  static bool get supported => defaultTargetPlatform == TargetPlatform.iOS;

  void Function(IosUpdaterProgress progress)? onProgress;
  bool _installed = false;

  void _install() {
    if (_installed) return;
    _installed = true;
    _channel.setMethodCallHandler((call) async {
      if (call.method != 'progress' || call.arguments is! Map) return;
      final data = Map<String, dynamic>.from(call.arguments as Map);
      onProgress?.call(
        IosUpdaterProgress(
          received: (data['received'] as num?)?.toInt() ?? 0,
          expected: (data['expected'] as num?)?.toInt() ?? 0,
          percent: (data['percent'] as num?)?.toDouble() ?? -1,
        ),
      );
    });
  }

  Future<bool> canOpenAltStore() async {
    if (!supported) return false;
    try {
      return await _channel.invokeMethod<bool>('canOpenAltStore') ?? false;
    } catch (_) {
      return false;
    }
  }

  Future<bool> canOpenSideStore() async {
    if (!supported) return false;
    try {
      return await _channel.invokeMethod<bool>('canOpenSideStore') ?? false;
    } catch (_) {
      return false;
    }
  }

  /// 唤起 AltStore / SideStore 添加更新源，之后由它们自动检查并签名安装新版本。
  Future<bool> openSource(String url, {bool sidestore = false}) async {
    if (!supported) return false;
    try {
      return await _channel.invokeMethod<bool>('openSource', {
        'url': url,
        'app': sidestore ? 'sidestore' : 'altstore',
      }) ?? false;
    } catch (_) {
      return false;
    }
  }

  Future<Map<String, dynamic>?> cachedPath(String fileName) async {
    if (!supported) return null;
    try {
      final result = await _channel.invokeMapMethod<String, dynamic>(
        'cachedPath',
        {'fileName': fileName},
      );
      return result == null || result['path'] is! String ? null : result;
    } catch (_) {
      return null;
    }
  }

  Future<Map<String, dynamic>> download(String url, String fileName) async {
    _install();
    final result = await _channel.invokeMapMethod<String, dynamic>(
      'download',
      {'url': url, 'fileName': fileName},
    );
    if (result == null || result['path'] is! String) {
      throw StateError('安装包下载未完成');
    }
    return result;
  }

  Future<void> cancel() async {
    try {
      await _channel.invokeMethod<void>('cancel');
    } catch (_) {}
  }

  /// 弹出系统分享面板，把安装包交给 AltStore / SideStore / 「文件」等应用。
  Future<bool> share(String path) async {
    if (!supported) return false;
    try {
      return await _channel.invokeMethod<bool>('share', {'path': path}) ?? false;
    } catch (_) {
      return false;
    }
  }
}
