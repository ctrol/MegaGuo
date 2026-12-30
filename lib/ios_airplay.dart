import 'dart:async';

import 'package:flutter/foundation.dart';
import 'package:flutter/services.dart';

/// iOS AirPlay 通道，与原生 AppDelegate 中的 AirPlayController 对应。
class IOSAirPlay {
  IOSAirPlay._();

  static final instance = IOSAirPlay._();
  static const MethodChannel _channel = MethodChannel('duanju/airplay');

  static bool get supported => defaultTargetPlatform == TargetPlatform.iOS;

  void Function(Map<String, dynamic> state)? onChanged;
  bool _installed = false;

  void _install() {
    if (_installed) return;
    _installed = true;
    _channel.setMethodCallHandler((call) async {
      if (call.method == 'airplayChanged' && call.arguments is Map) {
        onChanged?.call(Map<String, dynamic>.from(call.arguments as Map));
      }
    });
  }

  Future<Map<String, dynamic>> status() async {
    if (!supported) return const {};
    try {
      final result = await _channel.invokeMapMethod<String, dynamic>('status');
      return result ?? {};
    } catch (_) {
      return {};
    }
  }

  Future<bool> play(
    String url, {
    double position = 0,
    double rate = 1,
  }) async {
    _install();
    if (!supported) return false;
    try {
      final result = await _channel.invokeMethod<bool>('play', {
        'url': url,
        'position': position,
        'rate': rate,
      });
      return result == true;
    } catch (_) {
      return false;
    }
  }

  Future<void> pause() async {
    if (!supported) return;
    try {
      await _channel.invokeMethod<void>('pause');
    } catch (_) {}
  }

  Future<void> resume({double rate = 1}) async {
    if (!supported) return;
    try {
      await _channel.invokeMethod<void>('resume', {'rate': rate});
    } catch (_) {}
  }

  Future<void> seek(double position) async {
    if (!supported) return;
    try {
      await _channel.invokeMethod<void>('seek', {'position': position});
    } catch (_) {}
  }

  Future<void> setRate(double rate) async {
    if (!supported) return;
    try {
      await _channel.invokeMethod<void>('setRate', {'rate': rate});
    } catch (_) {}
  }

  Future<void> stop() async {
    if (!supported) return;
    try {
      await _channel.invokeMethod<void>('stop');
    } catch (_) {}
  }

  Future<void> showRoutePicker() async {
    _install();
    if (!supported) return;
    try {
      await _channel.invokeMethod<void>('showRoutePicker');
    } catch (_) {}
  }
}
