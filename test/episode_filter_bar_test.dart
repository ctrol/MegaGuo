import 'package:duanju_app/drama_details.dart';
import 'package:duanju_app/models.dart';
import 'package:duanju_app/ui/detail/episode_filter_bar.dart';
import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';

import 'support/fakes.dart';
import 'support/source_fixture.dart';

DramaDetail _torrentDetail(Drama drama) => DramaDetail(drama, [
  Episode({
    'currentEpisode': 1,
    'title': 'Alpha 1080P',
    'resolution': '1080P',
    'seeders': 5,
    'leechers': 10,
    'listedAt': '2026/12/20',
    'mediaSize': 2990000000,
    'tags': ['中字'],
  }, 1),
  Episode({
    'currentEpisode': 2,
    'title': 'Bravo 4K',
    'resolution': '4K',
    'seeders': 50,
    'leechers': 2,
    'listedAt': '2026/12/26',
    'mediaSize': 5000000000,
  }, 2),
  Episode({
    'currentEpisode': 3,
    'title': 'Charlie 1080P',
    'resolution': '1080P',
    'seeders': 20,
    'leechers': 30,
    'listedAt': '2026/12/22',
    'mediaSize': 3000000000,
    'tags': ['中字'],
  }, 3),
]);

void main() {
  setUpAll(installSourceFixture);

  testWidgets('filter bar filters and sorts torrent episodes', (tester) async {
    final first = drama('a', title: '剧甲');
    final repository = FakeRepository()
      ..details[first.id] = _torrentDetail(first);
    final details = DramaDetails(repository, await openStore(), first);
    addTearDown(details.dispose);
    await details.load();

    await tester.pumpWidget(
      MaterialApp(
        home: Scaffold(
          body: AnimatedBuilder(
            animation: details,
            builder: (context, _) => SingleChildScrollView(
              child: Column(
                crossAxisAlignment: CrossAxisAlignment.stretch,
                children: [
                  EpisodeFilterBar(details: details),
                  Text(
                    'view:${details.episodes.map((e) => e.number).join(',')}',
                  ),
                  if (details.episodes.isEmpty)
                    EpisodeFilterEmpty(details: details),
                  EpisodeMetaLine(
                    episode: Episode({
                      'currentEpisode': 1,
                      'resolution': '1080P',
                      'seeders': 0,
                      'mediaSize': 2990000000,
                      'listedAt': '2026/12/20',
                      'tags': ['中字'],
                    }, 1),
                    color: Colors.black,
                  ),
                ],
              ),
            ),
          ),
        ),
      ),
    );
    await tester.pumpAndSettle();
    expect(find.text('view:1,2,3'), findsOneWidget);
    expect(find.textContaining('中字'), findsWidgets);
    expect(find.textContaining('2.78GB'), findsOneWidget);

    await tester.tap(find.text('1080P'));
    await tester.pumpAndSettle();
    expect(find.text('view:1,3'), findsOneWidget);
    expect(find.text('显示 2 / 3 个种子'), findsOneWidget);

    await tester.tap(find.text('重置筛选').first);
    await tester.pumpAndSettle();
    expect(find.text('view:1,2,3'), findsOneWidget);

    await tester.tap(find.text('排序'));
    await tester.pumpAndSettle();
    await tester.tap(find.text('做种最多'));
    await tester.pumpAndSettle();
    expect(find.text('view:2,3,1'), findsOneWidget);

    await tester.tap(find.text('4K'));
    await tester.pumpAndSettle();
    expect(find.text('view:2'), findsOneWidget);
    await tester.tap(find.text('中字'));
    await tester.pumpAndSettle();
    expect(find.text('view:'), findsOneWidget);
    expect(find.text('没有符合当前筛选的种子'), findsOneWidget);
  });
}
