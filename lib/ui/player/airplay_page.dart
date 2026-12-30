import 'dart:async';

import 'package:flutter/material.dart';

import '../../app_language.dart';
import '../../ios_airplay.dart';
import '../../media_controls.dart';
import '../../models.dart';
import '../../playback_session.dart';
import '../theme/motion.dart';
import '../widgets/motion/motion_widgets.dart';
import 'playback_sheets.dart' show playerTheme;
import 'player_surface.dart' show formatClock;

/// iOS AirPlay 投屏控制页：复用现有播放进度、锁屏控制与退出后恢复本机播放的流程。
class AirPlayPage extends StatefulWidget {
  const AirPlayPage({
    super.key,
    required this.session,
    required this.initialPosition,
  });

  final PlaybackSession session;
  final double initialPosition;

  @override
  State<AirPlayPage> createState() => _AirPlayPageState();
}

class _AirPlayPageState extends State<AirPlayPage> {
  Timer? _timer;
  bool _leaving = false;
  bool _starting = true;
  bool _playing = false;
  bool _active = false;
  bool _failed = false;
  double _position = 0;
  double _duration = 0;
  double? _drag;
  String? _error;
  int _ticks = 0;

  PlaybackSession get _session => widget.session;

  @override
  void initState() {
    super.initState();
    _position = widget.initialPosition;
    IOSAirPlay.instance.onChanged = _onNativeState;
    _timer = Timer.periodic(const Duration(seconds: 1), (_) => _poll());
    unawaited(_start());
  }

  @override
  void dispose() {
    _timer?.cancel();
    IOSAirPlay.instance.onChanged = null;
    MediaControls.instance.release(this);
    super.dispose();
  }

  void _onNativeState(Map<String, dynamic> state) {
    if (!mounted || _leaving) return;
    final ready = state['ready'] == true;
    setState(() {
      _active = state['active'] == true;
      _playing = state['playing'] == true;
      _failed = state['failed'] == true;
      // AVPlayer 未就绪时 currentTime 会返回 0，不能覆盖进入投屏前的进度
      final position = state['position'];
      if (ready && position is num && position > 0) {
        _position = position.toDouble();
      }
      final duration = state['duration'];
      if (ready && duration is num && duration > 0) {
        _duration = duration.toDouble();
      }
    });
    _syncMedia();
  }

  Future<void> _poll() async {
    if (_leaving) return;
    final state = await IOSAirPlay.instance.status();
    if (!mounted || _leaving) return;
    _onNativeState(state);
    if (_active && ++_ticks % 5 == 0) _save();
    if (_duration > 0 && _position >= _duration - 1 && _playing) {
      await IOSAirPlay.instance.pause();
      _onNativeState(await IOSAirPlay.instance.status());
      _save();
    }
  }

  void _save({double? position}) {
    final current = position ?? _position;
    if (current < .1) return;
    unawaited(
      _session.store
          .saveWatch(
            WatchEntry(
              drama: _session.repository.catalogUpdates.current(
                _session.detail.drama,
              ),
              episode: _session.episode.number,
              position: current,
              duration: _duration,
              updatedAt: DateTime.now(),
            ),
            quiet: true,
          )
          .catchError((Object _) {}),
    );
  }

  Future<String> _airplayUrl(PlaybackPlan plan) async {
    final origin = await _session.repository.airplayOrigin();
    if (origin.isEmpty) return plan.url;
    final uri = Uri.tryParse(plan.url);
    final lan = Uri.tryParse(origin);
    if (uri == null || lan == null || !uri.hasScheme) return plan.url;
    return uri.replace(host: lan.host, port: lan.port).toString();
  }

  Future<void> _start() async {
    final plan = _session.currentPlan;
    if (plan == null || plan.url.isEmpty) {
      if (mounted) {
        setState(() {
          _starting = false;
          _error = tr('站源未返回播放地址，请重试');
        });
      }
      return;
    }
    String url;
    try {
      url = await _airplayUrl(plan);
    } catch (error) {
      if (mounted) {
        setState(() {
          _starting = false;
          _error = '$error';
        });
      }
      return;
    }
    final ok = await IOSAirPlay.instance.play(
      url,
      position: widget.initialPosition,
      rate: _session.speed,
    );
    if (!mounted || _leaving) return;
    setState(() {
      _starting = false;
      if (!ok) _error = tr('无法启动 AirPlay 播放');
    });
    if (ok) {
      await IOSAirPlay.instance.showRoutePicker();
      _syncMedia();
    }
  }

  void _syncMedia() {
    if (_leaving) return;
    MediaControls.instance.update(
      this,
      MediaState(
        title: _session.detail.drama.title,
        subtitle: '${_session.episode.title} · AirPlay',
        artwork: _session.repository.knownCover(_session.detail.drama) ?? '',
        active: true,
        playing: _playing,
        position: Duration(milliseconds: (_position * 1000).round()),
        duration: Duration(milliseconds: (_duration * 1000).round()),
        rate: 1,
        hasPrevious: false,
        hasNext: false,
        remote: true,
      ),
      _mediaCommand,
    );
  }

  void _mediaCommand(MediaCommand command, Duration? position) {
    if (_leaving || _starting) return;
    switch (command) {
      case MediaCommand.play:
        unawaited(IOSAirPlay.instance.resume(rate: _session.speed));
      case MediaCommand.pause:
        unawaited(IOSAirPlay.instance.pause());
      case MediaCommand.toggle:
        unawaited(
          _playing
              ? IOSAirPlay.instance.pause()
              : IOSAirPlay.instance.resume(rate: _session.speed),
        );
      case MediaCommand.seek:
        if (position == null || _duration <= 0) return;
        unawaited(IOSAirPlay.instance.seek(position.inMilliseconds / 1000));
      default:
        break;
    }
  }

  Future<void> _exit() async {
    if (_leaving) return;
    setState(() => _leaving = true);
    _timer?.cancel();
    final status = await IOSAirPlay.instance.status();
    final nativePosition = status['ready'] == true && status['position'] is num
        ? (status['position'] as num).toDouble()
        : 0.0;
    final position = nativePosition > 0
        ? nativePosition
        : (_position > 0 ? _position : widget.initialPosition);
    _save(position: position);
    await IOSAirPlay.instance.stop();
    if (mounted) Navigator.of(context).pop((_session.index, position));
  }

  @override
  Widget build(BuildContext context) => Theme(
    data: playerTheme(context),
    child: Builder(
      builder: (context) {
        final colors = Theme.of(context).colorScheme;
        final muted = TextStyle(fontSize: 13, color: colors.onSurfaceVariant);
        final max = _duration > 0 ? _duration : 1.0;
        final shown = (_drag ?? _position).clamp(0.0, max);
        final label = _leaving
            ? tr('正在结束投屏…')
            : _starting
            ? tr('正在连接 AirPlay…')
            : _failed
            ? tr('AirPlay 播放失败，请确认手机与电视处于同一 Wi-Fi')
            : _active
            ? _playing
                ? tr('正在 AirPlay 播放')
                : tr('已暂停')
            : tr('请在系统菜单中选择 AirPlay 设备');
        return PopScope(
          canPop: false,
          onPopInvokedWithResult: (didPop, _) {
            if (!didPop) unawaited(_exit());
          },
          child: Scaffold(
            appBar: AppBar(
              leading: BackButton(onPressed: _exit),
              title: Text(tr('投屏')),
            ),
            body: SafeArea(
              child: Center(
                child: SingleChildScrollView(
                  padding: const EdgeInsets.all(24),
                  child: ConstrainedBox(
                    constraints: const BoxConstraints(maxWidth: 480),
                    child: Column(
                      spacing: 12,
                      children: [
                        ToggleIconSwitcher(
                          child: Icon(
                            _active
                                ? Icons.cast_connected_rounded
                                : Icons.cast_rounded,
                            key: ValueKey(_active),
                            size: 56,
                            color: colors.primary,
                          ),
                        ),
                        Text(
                          tr('AirPlay 投屏'),
                          textAlign: TextAlign.center,
                          style: const TextStyle(
                            fontSize: 20,
                            fontWeight: FontWeight.w700,
                          ),
                        ),
                        Text(
                          '${_session.detail.drama.title} · ${_session.episode.title}',
                          textAlign: TextAlign.center,
                        ),
                        FadeSwitcher(
                          duration: Motion.short,
                          alignment: Alignment.topCenter,
                          child: Column(
                            key: ValueKey((label, _error)),
                            mainAxisSize: MainAxisSize.min,
                            spacing: 12,
                            children: [
                              Text(label, style: muted),
                              if (_error case final error?)
                                Text(
                                  error,
                                  textAlign: TextAlign.center,
                                  style: TextStyle(color: colors.error),
                                ),
                            ],
                          ),
                        ),
                        Slider(
                          value: shown,
                          max: max,
                          onChanged: _starting || _duration <= 0
                              ? null
                              : (value) => setState(() => _drag = value),
                          onChangeEnd: (value) {
                            setState(() {
                              _drag = null;
                              _position = value;
                            });
                            unawaited(
                              IOSAirPlay.instance.seek(value),
                            );
                          },
                        ),
                        Text(
                          '${formatClock(Duration(milliseconds: (shown * 1000).round()))} / ${formatClock(Duration(milliseconds: (_duration * 1000).round()))}',
                          style: muted.copyWith(
                            fontFeatures: const [FontFeature.tabularFigures()],
                          ),
                        ),
                        Row(
                          mainAxisAlignment: MainAxisAlignment.center,
                          spacing: 16,
                          children: [
                            IconButton(
                              onPressed: _starting || _leaving
                                  ? null
                                  : () async {
                                      await IOSAirPlay.instance.seek(
                                        (_position - 10).clamp(0, max),
                                      );
                                      _onNativeState(
                                        await IOSAirPlay.instance.status(),
                                      );
                                    },
                              icon: const Icon(Icons.replay_10_rounded),
                              iconSize: 32,
                              tooltip: tr('快退 10 秒'),
                            ),
                            IconButton(
                              onPressed: _starting || _leaving || _failed
                                  ? null
                                  : () async {
                                      if (_playing) {
                                        await IOSAirPlay.instance.pause();
                                      } else {
                                        await IOSAirPlay.instance
                                            .resume(rate: _session.speed);
                                      }
                                      _onNativeState(
                                        await IOSAirPlay.instance.status(),
                                      );
                                    },
                              icon: Icon(
                                _playing
                                    ? Icons.pause_rounded
                                    : Icons.play_arrow_rounded,
                              ),
                              iconSize: 44,
                              tooltip: _playing ? tr('暂停') : tr('播放'),
                            ),
                            IconButton(
                              onPressed: _starting || _leaving
                                  ? null
                                  : () async {
                                      await IOSAirPlay.instance.seek(
                                        (_position + 10).clamp(0, max),
                                      );
                                      _onNativeState(
                                        await IOSAirPlay.instance.status(),
                                      );
                                    },
                              icon: const Icon(Icons.forward_10_rounded),
                              iconSize: 32,
                              tooltip: tr('快进 10 秒'),
                            ),
                          ],
                        ),
                        const SizedBox(height: 8),
                        OutlinedButton.icon(
                          onPressed: _starting || _leaving
                              ? null
                              : () => unawaited(
                                  IOSAirPlay.instance.showRoutePicker(),
                                ),
                          icon: const Icon(Icons.cast_rounded),
                          label: Text(tr('选择 AirPlay 设备')),
                        ),
                        FilledButton.icon(
                          onPressed: _leaving ? null : _exit,
                          icon: const Icon(Icons.stop_rounded),
                          label: Text(tr('停止投屏')),
                        ),
                      ],
                    ),
                  ),
                ),
              ),
            ),
          ),
        );
      },
    ),
  );
}
