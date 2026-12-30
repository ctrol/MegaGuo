import 'dart:async';

import 'package:flutter/foundation.dart';

import 'core_bridge.dart';
import 'follow_state.dart';
import 'local_store.dart';
import 'models.dart';
import 'native_messages.dart';

const phoneEpisodeGroupSize = 30;
const wideEpisodeGroupSize = 50;
const otherResolutionFilter = '__other__';

enum EpisodeSortOrder { source, seeders, leechers, date, size }

int _resolutionRank(String value) {
  final upper = value.toUpperCase();
  if (upper.contains('4K') || upper.contains('2160')) return 2160;
  final match = RegExp(r'\d+').firstMatch(upper);
  return match == null ? 0 : int.parse(match.group(0)!);
}

class DramaDetails extends ChangeNotifier {
  DramaDetails(this.repository, this.store, Drama drama)
    : _drama = repository.catalogUpdates.current(drama),
      _epoch = store.profileEpoch {
    store.addListener(_onStoreChanged);
    load();
  }
  final AppRepository repository;
  final LocalStore store;
  final int _epoch;
  Drama _drama;
  List<Episode> _sourceEpisodes = const [];
  List<Episode> _episodes = const [];
  EpisodeSortOrder _episodeSort = EpisodeSortOrder.source;
  String _resolutionFilter = '';
  bool _subtitleOnly = false;
  List<DramaSeason> _seasons = const [];
  String _warning = '';
  String? _error;
  String _errorCode = '';
  bool _loading = false;
  bool _seasonsLoaded = false;
  int _group = 0;
  int _groupSize = phoneEpisodeGroupSize;
  int _generation = 0;
  bool _disposed = false;

  Drama get drama => _drama;
  List<Episode> get episodes => _episodes;
  List<Episode> get sourceEpisodes => _sourceEpisodes;
  bool get hasEpisodes => _sourceEpisodes.isNotEmpty;
  bool get hasUnresolvedEpisodes =>
      _sourceEpisodes.any((episode) => episode.resolution.isEmpty);
  bool get hasEpisodeMeta =>
      _sourceEpisodes.any((episode) => episode.hasTorrentMeta);
  EpisodeSortOrder get episodeSort => _episodeSort;
  String get resolutionFilter => _resolutionFilter;
  bool get subtitleOnly => _subtitleOnly;
  bool get filteringEpisodes =>
      _episodeSort != EpisodeSortOrder.source ||
      _resolutionFilter.isNotEmpty ||
      _subtitleOnly;
  bool get hasSubtitleTag => _sourceEpisodes.any(
    (episode) => episode.tags.any((tag) => tag.contains('中字')),
  );
  List<String> get resolutionOptions {
    final values =
        <String>{
          for (final episode in _sourceEpisodes)
            if (episode.resolution.isNotEmpty) episode.resolution,
        }.toList()..sort((a, b) {
          final rank = _resolutionRank(b).compareTo(_resolutionRank(a));
          return rank != 0 ? rank : a.compareTo(b);
        });
    return values;
  }

  List<Episode> _buildEpisodeView() {
    if (_resolutionFilter.isNotEmpty &&
        _resolutionFilter != otherResolutionFilter &&
        !resolutionOptions.contains(_resolutionFilter)) {
      _resolutionFilter = '';
    }
    final rows =
        <(int, Episode)>[
          for (var i = 0; i < _sourceEpisodes.length; i++)
            (i, _sourceEpisodes[i]),
        ].where((row) {
          final episode = row.$2;
          if (_resolutionFilter == otherResolutionFilter &&
              episode.resolution.isNotEmpty) {
            return false;
          }
          if (_resolutionFilter.isNotEmpty &&
              _resolutionFilter != otherResolutionFilter &&
              episode.resolution != _resolutionFilter) {
            return false;
          }
          if (_subtitleOnly && !episode.tags.any((tag) => tag.contains('中字'))) {
            return false;
          }
          return true;
        }).toList();
    int? seeders(Episode episode) => episode.seeders;
    int? leechers(Episode episode) => episode.leechers;
    int compare(int a, int b) => a.compareTo(b);
    switch (_episodeSort) {
      case EpisodeSortOrder.source:
        break;
      case EpisodeSortOrder.seeders:
        rows.sort((a, b) {
          final order = compare(seeders(b.$2) ?? -1, seeders(a.$2) ?? -1);
          return order != 0 ? order : a.$1.compareTo(b.$1);
        });
      case EpisodeSortOrder.leechers:
        rows.sort((a, b) {
          final order = compare(leechers(b.$2) ?? -1, leechers(a.$2) ?? -1);
          return order != 0 ? order : a.$1.compareTo(b.$1);
        });
      case EpisodeSortOrder.date:
        rows.sort((a, b) {
          final left = a.$2.listedAt.replaceAll(RegExp(r'\D'), '');
          final right = b.$2.listedAt.replaceAll(RegExp(r'\D'), '');
          final order = right.compareTo(left);
          return order != 0 ? order : a.$1.compareTo(b.$1);
        });
      case EpisodeSortOrder.size:
        rows.sort((a, b) {
          final order = compare(b.$2.mediaSize, a.$2.mediaSize);
          return order != 0 ? order : a.$1.compareTo(b.$1);
        });
    }
    return [for (final row in rows) row.$2];
  }

  void _applyEpisodeView({bool keepAnchor = false}) {
    final anchor = keepAnchor ? watch?.episode : null;
    _episodes = _buildEpisodeView();
    if (anchor != null) {
      final index = _episodes.indexWhere((episode) => episode.number == anchor);
      _group = index < 0 || _groupSize <= 0 ? 0 : index ~/ _groupSize;
    } else {
      _group = 0;
    }
    _notify();
  }

  void setEpisodeSort(EpisodeSortOrder sort) {
    if (sort == _episodeSort) return;
    _episodeSort = sort;
    _applyEpisodeView(keepAnchor: true);
  }

  void setResolutionFilter(String value) {
    if (value == _resolutionFilter) return;
    _resolutionFilter = value;
    _applyEpisodeView(keepAnchor: true);
  }

  void setSubtitleOnly(bool value) {
    if (value == _subtitleOnly) return;
    _subtitleOnly = value;
    _applyEpisodeView(keepAnchor: true);
  }

  void clearEpisodeFilters() {
    if (_episodeSort == EpisodeSortOrder.source &&
        _resolutionFilter.isEmpty &&
        !_subtitleOnly) {
      return;
    }
    _episodeSort = EpisodeSortOrder.source;
    _resolutionFilter = '';
    _subtitleOnly = false;
    _applyEpisodeView(keepAnchor: true);
  }

  List<DramaSeason> get seasons => _seasons;
  String get warning => localizeNativeMessage(_warning);
  String? get error => _error;
  String get errorCode => _errorCode;
  bool get loading => _loading;
  bool get allowed =>
      store.profileEpoch == _epoch && store.allowsSource(_drama.source);
  WatchEntry? get watch => allowed ? store.watched(_drama.id) : null;
  int get resumeIndex => resumeEpisodeIndex(_episodes, watch);
  int? get currentIndex {
    final number = watch?.episode;
    final index = _episodes.indexWhere((episode) => episode.number == number);
    return index < 0 ? null : index;
  }

  int get groupSize => _groupSize;
  int get groupCount => (_episodes.length / _groupSize).ceil();
  int get group => _group;
  List<Episode> get groupEpisodes => episodesIn(_group);

  List<Episode> episodesIn(int group) =>
      _episodes.skip(group * _groupSize).take(_groupSize).toList();

  String groupLabel(int group) {
    final start = group * _groupSize;
    final end = (start + _groupSize).clamp(0, _episodes.length) - 1;
    return '${_episodes[start].number}-${_episodes[end].number}';
  }

  void setGroupSize(int size) {
    assert(size > 0);
    if (size == _groupSize) return;
    final resume = resumeIndex;
    final anchor = resume ~/ _groupSize == _group
        ? resume
        : _group * _groupSize;
    _groupSize = size;
    _group = anchor ~/ size;
    _notify();
  }

  void selectGroup(int group) {
    if (group == _group || group < 0 || group >= groupCount) return;
    _group = group;
    _notify();
  }

  Future<void> load() async {
    if (!allowed) return;
    final generation = ++_generation;
    _loading = true;
    _error = null;
    _errorCode = '';
    _notify();
    if (!_seasons.any((season) => season.drama.id == _drama.id)) {
      _seasonsLoaded = false;
      unawaited(_loadSeasons(generation));
    }
    try {
      final detail = await repository.detail(_drama);
      if (!_current(generation)) return;
      _drama = repository.catalogUpdates.current(_drama).merge(detail.drama);
      _sourceEpisodes = detail.episodes;
      _episodes = _buildEpisodeView();
      _warning = detail.warning;
      _group = groupCount == 0 ? 0 : resumeIndex ~/ _groupSize;
      _loading = false;
      _notify();
      repository.catalogUpdates.publish(_drama, retryCover: true);
      unawaited(store.refreshDrama(_drama).catchError((Object _) {}));
      unawaited(_supplement(generation));
    } catch (error) {
      if (!_current(generation)) return;
      _error = error is AppFailure ? error.message : error.toString();
      _errorCode = error is AppFailure ? error.code : '';
      _loading = false;
      _notify();
      repository.catalogUpdates.publish(_drama, retryCover: true);
    }
  }

  Future<void> _loadSeasons(int generation) async {
    try {
      final seasons = await repository.seasons(_drama);
      if (!_current(generation)) return;
      _seasons = seasons;
      _seasonsLoaded = true;
      _notify();
      _seedFollowSeasons();
    } catch (_) {}
  }

  void _seedFollowSeasons() {
    if (!_seasonsLoaded || !allowed) return;
    if (_seasons.isEmpty) {
      if (!SourceSite.byId(_drama.source).seasons ||
          !store.isFavorite(_drama.id)) {
        return;
      }
      final state = store.following(_drama.id);
      if (state == null ||
          (state.seasonsSeeded &&
              state.seasonsCataloged &&
              state.seriesCatalog.isEmpty)) {
        return;
      }
      unawaited(
        store
            .observeFollowSeasons(_drama.id, const [], baseline: true)
            .catchError((Object _) {}),
      );
      return;
    }
    final catalog = catalogFromDramaSeasons(_seasons);
    final targets = <String, List<DramaSeason>>{};
    for (final season in _seasons) {
      final id = season.drama.id;
      if (!store.isFavorite(id)) continue;
      final state = store.following(id);
      if (state == null) continue;
      if (!state.seasonsSeeded ||
          !state.seasonsCataloged ||
          !sameSeriesCatalog(state.seriesCatalog, catalog)) {
        targets[id] = _seasons;
      }
    }
    if (targets.isEmpty) return;
    unawaited(
      store
          .observeFollowSeasonsBatch(targets, baseline: true)
          .catchError((Object _) {}),
    );
  }

  void _onStoreChanged() {
    _seedFollowSeasons();
    _notify();
  }

  Future<void> selectSeason(DramaSeason season) async {
    if (!allowed || season.drama.id == _drama.id) return;
    _drama = repository.catalogUpdates.current(season.drama);
    _sourceEpisodes = const [];
    _episodes = const [];
    _warning = '';
    _group = 0;
    _notify();
    await load();
  }

  Future<void> _supplement(int generation) async {
    try {
      final fresh = await repository.supplementMetadata(_drama);
      if (fresh == null || !_current(generation)) return;
      _drama = _drama.merge(fresh);
      _notify();
      repository.catalogUpdates.publish(_drama);
      await store.refreshDrama(_drama);
    } catch (_) {}
  }

  bool _current(int generation) =>
      !_disposed && generation == _generation && allowed;

  void _notify() {
    if (!_disposed) notifyListeners();
  }

  @override
  void dispose() {
    _disposed = true;
    store.removeListener(_onStoreChanged);
    super.dispose();
  }
}
