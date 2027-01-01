import 'dart:async';

import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:url_launcher/url_launcher.dart';

import '../app_language.dart';
import '../app_update.dart';
import '../core_bridge.dart';
import '../ios_updater.dart';
import '../local_store.dart';
import 'app_scope.dart';
import 'modules/module_update_prompt.dart';
import 'widgets/focus_ring.dart';

var _backgroundStarted = false;
var _checked = false;
const _manualCooldown = Duration(seconds: 30);
DateTime? _lastManualCheck;
AppUpdate? _lastManualUpdate;

enum _UpdateChoice {
  mute,
  skip,
  dismiss,
  download,
  mirrorDownload,
  altStore,
  sideStore,
  inAppDownload,
}

void startBackgroundStartupTasks(BuildContext context, LocalStore store) {
  final repository = AppScope.of(context).repository;
  repository.bundledUpdates.start();
  if (_backgroundStarted) return;
  _backgroundStarted = true;
  if (store.shareUsage) {
    unawaited(
      currentAppVersion()
          .then((current) => repository.reportUsage(current))
          .catchError((_) {}),
    );
  }
}

Future<void> runStartupChecks(
  BuildContext context,
  LocalStore store, {
  bool checkModules = true,
}) async {
  startBackgroundStartupTasks(context, store);
  await _checkAppUpdateAtStartup(context, store);
  if (checkModules && context.mounted) {
    await checkModuleUpdatesAtStartup(context, store);
  }
}

Future<void> _checkAppUpdateAtStartup(
  BuildContext context,
  LocalStore store,
) async {
  if (_checked) return;
  _checked = true;
  final repository = AppScope.of(context).repository;
  final String current;
  final AppUpdate update;
  try {
    current = await currentAppVersion();
    if (!store.checkUpdates) return;
    final latest = await repository.checkUpdate(current);
    if (latest == null) return;
    update = latest;
  } catch (_) {
    return;
  }
  if (update.version == store.ignoredUpdate || !context.mounted) return;
  final choice = await _askUpdate(context, current, update, manual: false);
  switch (choice) {
    case _UpdateChoice.mute:
      await store.setCheckUpdates(false);
    case _UpdateChoice.skip:
      await store.setIgnoredUpdate(update.version);
    case _UpdateChoice.dismiss || null:
      return;
    default:
      if (context.mounted) {
        await _handleUpdateAction(context, choice, update);
      }
  }
}

Future<void> checkUpdateManually(BuildContext context) async {
  final repository = AppScope.of(context).repository;
  final messenger = ScaffoldMessenger.of(context);
  final String current;
  final AppUpdate? update;
  try {
    current = await currentAppVersion();
    final last = _lastManualCheck;
    if (last != null && DateTime.now().difference(last) < _manualCooldown) {
      update = _lastManualUpdate;
    } else {
      update = await repository.checkUpdate(current);
      _lastManualCheck = DateTime.now();
      _lastManualUpdate = update;
    }
  } catch (failure) {
    messenger.showSnackBar(
      SnackBar(
        content: Text(switch (failure) {
          AppFailure() when failure.rawMessage.startsWith('检查更新失败：') =>
            failure.message,
          AppFailure() => tr('检查更新失败：{0}', [failure]),
          _ => tr('检查更新失败，请稍后再试'),
        }),
      ),
    );
    return;
  }
  if (update == null) {
    messenger.showSnackBar(SnackBar(content: Text(tr('已是最新版本'))));
    return;
  }
  if (!context.mounted) return;
  final choice = await _askUpdate(context, current, update, manual: true);
  if (!context.mounted || choice == null) return;
  await _handleUpdateAction(context, choice, update);
}

Future<_UpdateChoice?> _askUpdate(
  BuildContext context,
  String current,
  AppUpdate update, {
  required bool manual,
}) async {
  final hasDirect = update.downloadUrl.isNotEmpty;
  var canAltStore = false;
  var canSideStore = false;
  if (IosUpdater.supported) {
    final results = await Future.wait([
      IosUpdater.instance.canOpenAltStore(),
      IosUpdater.instance.canOpenSideStore(),
    ]);
    canAltStore = results[0];
    canSideStore = results[1];
  }
  if (!context.mounted) return null;

  final canInApp = IosUpdater.supported && hasDirect;
  final primary = canAltStore
      ? (choice: _UpdateChoice.altStore, label: tr('AltStore 更新'))
      : canSideStore
          ? (choice: _UpdateChoice.sideStore, label: tr('SideStore 更新'))
          : canInApp
              ? (choice: _UpdateChoice.inAppDownload, label: tr('应用内下载'))
              : (choice: _UpdateChoice.download, label: tr('更新'));

  final secondary = <({_UpdateChoice choice, String label})>[];
  if ((primary.choice == _UpdateChoice.altStore ||
          primary.choice == _UpdateChoice.sideStore) &&
      canInApp) {
    secondary.add((choice: _UpdateChoice.inAppDownload, label: tr('应用内下载')));
  }
  if (hasDirect && primary.choice != _UpdateChoice.inAppDownload) {
    secondary.add((choice: _UpdateChoice.mirrorDownload, label: tr('加速下载')));
  }
  if (!manual) {
    secondary.add((choice: _UpdateChoice.mute, label: tr('不再提醒')));
    secondary.add((choice: _UpdateChoice.skip, label: tr('忽略此版本')));
  }
  secondary.add((choice: _UpdateChoice.dismiss, label: tr('忽略')));

  return showDialog<_UpdateChoice>(
    context: context,
    builder: (dialogContext) => AlertDialog(
      title: Text(tr('发现新版本 {0}', [update.version])),
      content: Text(
        manual
            ? tr('当前版本 {0}。', [current])
            : tr('当前版本 {0}。选「不再提醒」后可在设置 › 关于中重新打开检查更新。', [current]),
      ),
      actions: [
        for (final item in secondary)
          FocusRing(
            child: TextButton(
              onPressed: () => Navigator.pop(dialogContext, item.choice),
              child: Text(item.label),
            ),
          ),
        FocusRing(
          child: FilledButton(
            autofocus: true,
            onPressed: () => Navigator.pop(dialogContext, primary.choice),
            child: Text(primary.label),
          ),
        ),
      ],
    ),
  );
}

Future<void> _handleUpdateAction(
  BuildContext context,
  _UpdateChoice choice,
  AppUpdate update,
) async {
  switch (choice) {
    case _UpdateChoice.altStore:
      await _openSource(context, update, sidestore: false);
    case _UpdateChoice.sideStore:
      await _openSource(context, update, sidestore: true);
    case _UpdateChoice.inAppDownload:
      await _downloadInApp(context, update);
    case _UpdateChoice.mirrorDownload:
      await _openMirrorDownload(context, update);
    case _UpdateChoice.download:
      await _openRelease(context, update.url);
    case _UpdateChoice.mute || _UpdateChoice.skip || _UpdateChoice.dismiss:
      return;
  }
}

Future<void> _openSource(
  BuildContext context,
  AppUpdate update, {
  required bool sidestore,
}) async {
  final messenger = ScaffoldMessenger.of(context);
  final opened = await IosUpdater.instance.openSource(
    iosAltStoreSourceUrl,
    sidestore: sidestore,
  );
  if (!context.mounted) return;
  if (opened) {
    messenger.showSnackBar(
      SnackBar(
        content: Text(
          sidestore
              ? tr('已在 SideStore 添加更新源，请在 SideStore 的「更新」中安装')
              : tr('已在 AltStore 添加更新源，请在 AltStore 的「更新」中安装'),
        ),
      ),
    );
    return;
  }
  messenger.showSnackBar(
    SnackBar(
      content: Text(
        sidestore
            ? tr('无法唤起 SideStore，请改用应用内下载或浏览器下载')
            : tr('无法唤起 AltStore，请改用应用内下载或浏览器下载'),
      ),
    ),
  );
  if (update.downloadUrl.isNotEmpty) {
    await _downloadInApp(context, update);
  } else {
    await _openRelease(context, update.url);
  }
}

Future<void> _downloadInApp(BuildContext context, AppUpdate update) async {
  if (!IosUpdater.supported || update.downloadUrl.isEmpty) {
    await _openMirrorDownload(context, update);
    return;
  }
  final updater = IosUpdater.instance;
  final messenger = ScaffoldMessenger.of(context);
  final fileName =
      'megaguo-${update.version.replaceAll('+', '-')}-ios-unsigned.ipa';

  var url = update.downloadUrl;
  messenger
    ..hideCurrentSnackBar()
    ..showSnackBar(SnackBar(content: Text(tr('正在选择可用镜像…'))));
  try {
    url = await AppScope.of(context).repository.resolveUpdateDownload(url);
  } catch (_) {}
  if (!context.mounted) return;
  messenger.hideCurrentSnackBar();

  String? path;
  final cached = await updater.cachedPath(fileName);
  if (cached != null &&
      (update.size == 0 ||
          (cached['size'] as num?)?.toInt() == update.size)) {
    path = cached['path'] as String?;
  }
  if (!context.mounted) return;

  if (path == null) {
    final progress = ValueNotifier<double>(0);
    BuildContext? progressContext;
    var canceled = false;
    final progressDialog = showDialog<void>(
      context: context,
      barrierDismissible: false,
      builder: (dialogContext) {
        progressContext = dialogContext;
        return ValueListenableBuilder<double>(
          valueListenable: progress,
          builder: (_, value, _) => AlertDialog(
            title: Text(tr('正在下载安装包…')),
            content: Column(
              mainAxisSize: MainAxisSize.min,
              children: [
                LinearProgressIndicator(value: value < 0 ? null : value),
                const SizedBox(height: 12),
                Text(value < 0 ? '' : '${(value * 100).toStringAsFixed(0)}%'),
              ],
            ),
            actions: [
              FocusRing(
                child: TextButton(
                  onPressed: () {
                    canceled = true;
                    unawaited(updater.cancel());
                  },
                  child: Text(tr('取消')),
                ),
              ),
            ],
          ),
        );
      },
    );
    updater.onProgress = (event) => progress.value = event.percent;
    Map<String, dynamic>? result;
    Object? failure;
    try {
      result = await updater.download(url, fileName);
    } catch (error) {
      failure = error;
    } finally {
      updater.onProgress = null;
      final dialogContext = progressContext;
      if (dialogContext != null && dialogContext.mounted) {
        Navigator.pop(dialogContext);
      }
      await progressDialog;
    }
    if (canceled || !context.mounted) return;
    if (result != null) {
      path = result['path'] as String?;
    } else {
      final message = failure is PlatformException
          ? failure.message ?? ''
          : failure?.toString() ?? '';
      messenger.showSnackBar(
        SnackBar(content: Text(tr('安装包下载失败：{0}', [message]))),
      );
      await _openMirrorDownload(context, update);
      return;
    }
  }

  if (!context.mounted || path == null) return;
  final shared = await showDialog<bool>(
    context: context,
    builder: (dialogContext) => AlertDialog(
      title: Text(tr('下载完成')),
      content: Text(
        tr('iOS 不允许应用静默覆盖安装，最后一步需在 AltStore / SideStore 或「文件」中确认。'),
      ),
      actions: [
        FocusRing(
          child: TextButton(
            onPressed: () => Navigator.pop(dialogContext, false),
            child: Text(tr('稍后')),
          ),
        ),
        FocusRing(
          child: FilledButton(
            autofocus: true,
            onPressed: () => Navigator.pop(dialogContext, true),
            child: Text(tr('选择安装方式')),
          ),
        ),
      ],
    ),
  );
  if (shared != true || !context.mounted) return;
  final opened = await updater.share(path);
  if (!context.mounted) return;
  if (!opened) {
    messenger.showSnackBar(
      SnackBar(
        content: Text(
          tr('已保存到「文件」App 的 Updates 目录，请分享给 AltStore / Sideloadly 安装'),
        ),
      ),
    );
  }
}

Future<void> _openMirrorDownload(BuildContext context, AppUpdate update) async {
  final repository = AppScope.of(context).repository;
  final messenger = ScaffoldMessenger.of(context);
  messenger
    ..hideCurrentSnackBar()
    ..showSnackBar(SnackBar(content: Text(tr('正在选择可用镜像…'))));
  try {
    final resolved = await repository.resolveUpdateDownload(update.downloadUrl);
    if (!context.mounted) return;
    messenger.hideCurrentSnackBar();
    await _openRelease(context, resolved);
  } catch (_) {
    if (!context.mounted) return;
    messenger
      ..hideCurrentSnackBar()
      ..showSnackBar(SnackBar(content: Text(tr('镜像暂不可用，已改为打开 GitHub 发布页'))));
    await _openRelease(context, update.url);
  }
}

Future<void> _openRelease(BuildContext context, String url) async {
  final opened = await launchUrl(
    Uri.parse(url),
    mode: LaunchMode.externalApplication,
  ).catchError((_) => false);
  if (opened) return;
  await Clipboard.setData(ClipboardData(text: url));
  if (context.mounted) {
    ScaffoldMessenger.of(
      context,
    ).showSnackBar(SnackBar(content: Text(tr('无法打开浏览器，链接已复制'))));
  }
}
