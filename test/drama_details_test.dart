import 'package:duanju_app/drama_details.dart';
import 'package:duanju_app/models.dart';
import 'package:duanju_app/local_store.dart';
import 'package:flutter_test/flutter_test.dart';

import 'support/fakes.dart';
import 'support/source_fixture.dart';

DramaDetails _open(FakeRepository repository, LocalStore store, Drama drama) {
  final details = DramaDetails(repository, store, drama);
  addTearDown(details.dispose);
  return details;
}

void main() {
  setUpAll(installSourceFixture);
  final first = drama('a', title: '剧甲');

  test('loads episodes and opens the group of the resume episode', () async {
    final repository = FakeRepository()
      ..details[first.id] = dramaDetail(
        Drama(id: first.id, source: first.source, title: '剧甲', tags: ['甜宠']),
      );
    final store = await openStore();
    await store.saveWatch(watching(first, episode: 35));
    final details = _open(repository, store, first);
    await pumpEventQueue();

    expect(details.loading, isFalse);
    expect(details.drama.tags, ['甜宠']);
    expect(details.episodes, hasLength(80));
    expect(details.groupCount, 3);
    expect(details.group, 1);
    expect(details.groupLabel(2), '61-80');
    expect(details.groupEpisodes.first.number, 31);
    expect(details.currentIndex, 34);
    expect(details.resumeIndex, 34);

    details.selectGroup(2);
    expect(details.groupEpisodes.map((episode) => episode.number).last, 80);
  });

  test(
    'switching group sizes keeps the resume episode and page boundaries',
    () async {
      final repository = FakeRepository()
        ..details[first.id] = dramaDetail(first, count: 80);
      final store = await openStore();
      await store.saveWatch(watching(first, episode: 51));
      final details = _open(repository, store, first)..setGroupSize(50);
      await pumpEventQueue();

      expect(details.groupCount, 2);
      expect(details.group, 1);
      expect(details.groupLabel(0), '1-50');
      expect(details.groupLabel(1), '51-80');
      expect(details.groupEpisodes.first.number, 51);
      expect(details.groupEpisodes.last.number, 80);

      details.setGroupSize(30);
      expect(details.groupCount, 3);
      expect(details.groupLabel(details.group), '31-60');
      details.selectGroup(0);
      details.setGroupSize(50);
      expect(details.group, 0);
    },
  );

  test('a finished episode resumes from the next one', () async {
    final repository = FakeRepository()
      ..details[first.id] = dramaDetail(first, count: 10);
    final store = await openStore();
    await store.saveWatch(watching(first, episode: 4, position: 100));
    final details = _open(repository, store, first);
    await pumpEventQueue();

    expect(details.currentIndex, 3);
    expect(details.resumeIndex, 4);
    expect(details.groupCount, 1);
  });

  test('failures keep the drama and can be retried', () async {
    final repository = FakeRepository()..detailFailure = '站源超时';
    final details = _open(repository, await openStore(), first);
    await pumpEventQueue();

    expect(details.error, contains('站源超时'));
    expect(details.drama.title, '剧甲');
    expect(details.episodes, isEmpty);

    repository
      ..detailFailure = ''
      ..details[first.id] = dramaDetail(first, count: 3);
    await details.load();
    expect(details.error, isNull);
    expect(details.episodes, hasLength(3));
  });

  test('sources outside the profile are never requested', () async {
    final repository = FakeRepository();
    final store = await openStore(viewerPreferences);
    final details = _open(repository, store, drama('x', source: 'dsd'));
    await pumpEventQueue();

    expect(details.allowed, isFalse);
    expect(repository.detailRequests, 0);
  });

  test(
    'loading newly added seasons in details updates catalog without creating unread notices',
    () async {
      final s1 = drama('s1', title: '长歌 第一季', episodes: 60);
      final s2 = drama('s2', title: '长歌 第二季', episodes: 50);
      final s3 = drama('s3', title: '长歌 第三季', episodes: 40);
      final store = await openStore();
      await store.toggleFavorite(s1);
      await store.observeFollowSeasons(s1.id, [
        DramaSeason(number: 1, drama: s1),
        DramaSeason(number: 2, drama: s2),
      ], baseline: true);

      final repository = FakeRepository()
        ..details[s1.id] = dramaDetail(s1, count: 60)
        ..seasonLists[s1.id] = [
          DramaSeason(number: 1, drama: s1),
          DramaSeason(number: 2, drama: s2),
          DramaSeason(number: 3, drama: s3),
        ];
      _open(repository, store, s1);
      await pumpEventQueue();

      final state = store.following(s1.id)!;
      expect(state.seriesCatalog.length, 3);
      expect(state.hasUpdates, isFalse);
      expect(state.seriesSeasons[s3.id]?.read, isTrue);
    },
  );

  test(
    'single-season follow opened in details seeds baseline so later season 2 notifies',
    () async {
      final s1 = drama('s1', title: '独季新剧', episodes: 60);
      final s2 = drama('s2', title: '独季新剧 第二季', episodes: 50);
      final store = await openStore();
      final repository = FakeRepository()
        ..details[s1.id] = dramaDetail(s1, count: 60);
      _open(repository, store, s1);
      await pumpEventQueue();

      await store.toggleFavorite(s1);
      await pumpEventQueue();
      final seeded = store.following(s1.id)!;
      expect(seeded.seasonsSeeded, isTrue);
      expect(seeded.seasonsCataloged, isTrue);

      await store.observeFollowSeasons(s1.id, [
        DramaSeason(number: 1, drama: s1),
        DramaSeason(number: 2, drama: s2),
      ]);
      expect(store.following(s1.id)?.hasUpdates, isTrue);
      expect(store.following(s1.id)?.updateBadge, '第2季已上线');
    },
  );

  test(
    'failed season request in details does not seed single-season baseline',
    () async {
      final s1 = drama('s1', title: '超时剧', episodes: 60);
      final store = await openStore();
      await store.toggleFavorite(s1);
      final repository = FakeRepository()
        ..details[s1.id] = dramaDetail(s1, count: 60)
        ..seasonFailure = '站源超时';
      _open(repository, store, s1);
      await pumpEventQueue();

      expect(store.following(s1.id)?.seasonsSeeded, isFalse);
    },
  );

  test('torrent episodes filter and sort by seed metadata', () async {
    final repository = FakeRepository();
    final chapters = [
      Episode({
        'currentEpisode': 1,
        'title': 'A 1080P',
        'resolution': '1080P',
        'seeders': 5,
        'leechers': 10,
        'listedAt': '2026/12/20',
        'mediaSize': 2990000000,
        'tags': ['中字'],
      }, 1),
      Episode({
        'currentEpisode': 2,
        'title': 'B 4K',
        'resolution': '4K',
        'seeders': 50,
        'leechers': 2,
        'listedAt': '2026/12/26',
        'mediaSize': 5000000000,
      }, 2),
      Episode({
        'currentEpisode': 3,
        'title': 'C 1080P',
        'resolution': '1080P',
        'seeders': 20,
        'leechers': 30,
        'listedAt': '2026/12/22',
        'mediaSize': 3000000000,
        'tags': ['中字'],
      }, 3),
      Episode({
        'currentEpisode': 4,
        'title': 'D',
        'seeders': 1,
        'leechers': 1,
        'listedAt': '2026/12/01',
        'mediaSize': 1000000000,
      }, 4),
    ];
    repository.details[first.id] = DramaDetail(first, chapters);
    final details = _open(repository, await openStore(), first);
    await pumpEventQueue();

    expect(details.hasEpisodes, isTrue);
    expect(details.hasEpisodeMeta, isTrue);
    expect(details.resolutionOptions, ['4K', '1080P']);
    expect(details.hasUnresolvedEpisodes, isTrue);
    expect(chapters.first.hasTorrentMeta, isTrue);
    expect(chapters.first.sizeLabel, '2.78GB');
    expect(chapters.first.tags, ['中字']);
    expect(Episode({'currentEpisode': 1}, 1).hasTorrentMeta, isFalse);
    expect(Episode({'currentEpisode': 1}, 1).sizeLabel, '');

    details.setEpisodeSort(EpisodeSortOrder.seeders);
    expect(details.episodes.map((episode) => episode.number), [2, 3, 1, 4]);
    details.setEpisodeSort(EpisodeSortOrder.date);
    expect(details.episodes.map((episode) => episode.number), [2, 3, 1, 4]);
    details.setEpisodeSort(EpisodeSortOrder.size);
    expect(details.episodes.map((episode) => episode.number), [2, 3, 1, 4]);
    details.setEpisodeSort(EpisodeSortOrder.leechers);
    expect(details.episodes.map((episode) => episode.number), [3, 1, 2, 4]);

    details.setResolutionFilter('1080P');
    expect(details.episodes.map((episode) => episode.number), [3, 1]);
    expect(details.groupCount, 1);
    details.setResolutionFilter(otherResolutionFilter);
    expect(details.episodes.map((episode) => episode.number), [4]);
    details.setResolutionFilter('');
    details.setSubtitleOnly(true);
    expect(details.episodes.map((episode) => episode.number), [3, 1]);

    details.setResolutionFilter('4K');
    expect(details.episodes, isEmpty);
    expect(details.hasEpisodes, isTrue);
    expect(details.filteringEpisodes, isTrue);

    details.clearEpisodeFilters();
    expect(details.episodes.map((episode) => episode.number), [1, 2, 3, 4]);
    expect(details.filteringEpisodes, isFalse);
  });
}
