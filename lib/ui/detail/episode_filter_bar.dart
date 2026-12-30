import 'package:flutter/material.dart';

import '../../app_language.dart';
import '../../drama_details.dart';
import '../../models.dart';

const _tabularFigures = [FontFeature.tabularFigures()];

String _sortLabel(EpisodeSortOrder order) => switch (order) {
  EpisodeSortOrder.source => tr('默认顺序'),
  EpisodeSortOrder.seeders => tr('做种最多'),
  EpisodeSortOrder.leechers => tr('下载最多'),
  EpisodeSortOrder.date => tr('最新收录'),
  EpisodeSortOrder.size => tr('文件最大'),
};

class EpisodeFilterBar extends StatelessWidget {
  const EpisodeFilterBar({super.key, required this.details});

  final DramaDetails details;

  @override
  Widget build(BuildContext context) {
    if (!details.hasEpisodeMeta) return const SizedBox.shrink();
    final colors = Theme.of(context).colorScheme;
    final resolutions = details.resolutionOptions;
    final hasOther = resolutions.isNotEmpty && details.hasUnresolvedEpisodes;
    return Column(
      crossAxisAlignment: CrossAxisAlignment.stretch,
      spacing: 8,
      children: [
        Row(
          spacing: 8,
          children: [
            Expanded(
              child: SingleChildScrollView(
                scrollDirection: Axis.horizontal,
                clipBehavior: Clip.none,
                child: Row(
                  spacing: 8,
                  children: [
                    _FilterChip(
                      label: tr('全部'),
                      selected: details.resolutionFilter.isEmpty,
                      onTap: () => details.setResolutionFilter(''),
                    ),
                    for (final resolution in resolutions)
                      _FilterChip(
                        label: resolution,
                        selected: details.resolutionFilter == resolution,
                        onTap: () => details.setResolutionFilter(resolution),
                      ),
                    if (hasOther)
                      _FilterChip(
                        label: tr('其他'),
                        selected:
                            details.resolutionFilter == otherResolutionFilter,
                        onTap: () =>
                            details.setResolutionFilter(otherResolutionFilter),
                      ),
                    if (details.hasSubtitleTag)
                      _FilterChip(
                        label: tr('中字'),
                        selected: details.subtitleOnly,
                        onTap: () =>
                            details.setSubtitleOnly(!details.subtitleOnly),
                      ),
                  ],
                ),
              ),
            ),
            _SortButton(details: details),
          ],
        ),
        if (details.filteringEpisodes)
          Row(
            children: [
              Expanded(
                child: Text(
                  tr('显示 {0} / {1} 个种子', [
                    details.episodes.length,
                    details.sourceEpisodes.length,
                  ]),
                  style: TextStyle(
                    fontSize: 12,
                    color: colors.onSurfaceVariant,
                    fontFeatures: _tabularFigures,
                  ),
                ),
              ),
              InkWell(
                borderRadius: BorderRadius.circular(6),
                onTap: details.clearEpisodeFilters,
                child: Padding(
                  padding: const EdgeInsets.symmetric(
                    horizontal: 6,
                    vertical: 3,
                  ),
                  child: Text(
                    tr('重置筛选'),
                    style: TextStyle(
                      fontSize: 12,
                      fontWeight: FontWeight.w600,
                      color: colors.primary,
                    ),
                  ),
                ),
              ),
            ],
          ),
      ],
    );
  }
}

class _FilterChip extends StatelessWidget {
  const _FilterChip({
    required this.label,
    required this.selected,
    required this.onTap,
  });

  final String label;
  final bool selected;
  final VoidCallback onTap;

  @override
  Widget build(BuildContext context) {
    final colors = Theme.of(context).colorScheme;
    return Material(
      color: selected ? colors.primary : colors.surfaceContainerHighest,
      shape: RoundedRectangleBorder(
        borderRadius: BorderRadius.circular(999),
        side: selected
            ? BorderSide.none
            : BorderSide(color: colors.outlineVariant.withValues(alpha: .55)),
      ),
      clipBehavior: Clip.antiAlias,
      child: InkWell(
        onTap: onTap,
        child: Padding(
          padding: const EdgeInsets.symmetric(horizontal: 12, vertical: 7),
          child: Text(
            label,
            maxLines: 1,
            style: TextStyle(
              fontSize: 12.5,
              fontWeight: selected ? FontWeight.w700 : FontWeight.w500,
              color: selected ? colors.onPrimary : colors.onSurfaceVariant,
              fontFeatures: _tabularFigures,
            ),
          ),
        ),
      ),
    );
  }
}

class _SortButton extends StatelessWidget {
  const _SortButton({required this.details});

  final DramaDetails details;

  @override
  Widget build(BuildContext context) {
    final colors = Theme.of(context).colorScheme;
    final current = details.episodeSort;
    return PopupMenuButton<EpisodeSortOrder>(
      tooltip: tr('排序'),
      initialValue: current,
      onSelected: details.setEpisodeSort,
      position: PopupMenuPosition.under,
      shape: RoundedRectangleBorder(borderRadius: BorderRadius.circular(14)),
      itemBuilder: (context) => [
        for (final order in EpisodeSortOrder.values)
          PopupMenuItem<EpisodeSortOrder>(
            value: order,
            height: 40,
            child: Row(
              spacing: 8,
              children: [
                SizedBox(
                  width: 16,
                  child: order == current
                      ? Icon(
                          Icons.check_rounded,
                          size: 16,
                          color: colors.primary,
                        )
                      : null,
                ),
                Text(
                  _sortLabel(order),
                  style: TextStyle(
                    fontSize: 13.5,
                    fontWeight: order == current
                        ? FontWeight.w700
                        : FontWeight.w500,
                  ),
                ),
              ],
            ),
          ),
      ],
      child: Container(
        height: 34,
        padding: const EdgeInsets.symmetric(horizontal: 10),
        decoration: BoxDecoration(
          color: colors.surfaceContainerHighest,
          borderRadius: BorderRadius.circular(999),
          border: Border.all(
            color: colors.outlineVariant.withValues(alpha: .55),
          ),
        ),
        child: Row(
          mainAxisSize: MainAxisSize.min,
          spacing: 4,
          children: [
            Icon(
              Icons.swap_vert_rounded,
              size: 16,
              color: colors.onSurfaceVariant,
            ),
            Text(
              current == EpisodeSortOrder.source
                  ? tr('排序')
                  : _sortLabel(current),
              style: TextStyle(
                fontSize: 12.5,
                fontWeight: FontWeight.w600,
                color: colors.onSurfaceVariant,
              ),
            ),
            Icon(
              Icons.arrow_drop_down_rounded,
              size: 18,
              color: colors.onSurfaceVariant,
            ),
          ],
        ),
      ),
    );
  }
}

class EpisodeMetaLine extends StatelessWidget {
  const EpisodeMetaLine({
    super.key,
    required this.episode,
    required this.color,
    this.fontSize = 11.5,
  });

  final Episode episode;
  final Color color;
  final double fontSize;

  @override
  Widget build(BuildContext context) {
    final errorColor = Theme.of(context).colorScheme.error;
    final base = TextStyle(
      fontSize: fontSize,
      height: 1.25,
      color: color,
      fontFeatures: _tabularFigures,
    );
    final dim = base.copyWith(
      color: color.withValues(alpha: .82),
      fontWeight: FontWeight.w500,
    );
    final strong = base.copyWith(fontWeight: FontWeight.w700);
    final parts = <InlineSpan>[];
    void addText(String text, {TextStyle? style}) {
      if (parts.isNotEmpty) {
        parts.add(TextSpan(text: ' · ', style: dim));
      }
      parts.add(TextSpan(text: text, style: style ?? dim));
    }

    for (final tag in episode.tags) {
      addText(tag, style: strong);
    }
    if (episode.resolution.isNotEmpty) {
      addText(episode.resolution, style: strong);
    }
    if (episode.sizeLabel.isNotEmpty) {
      addText(episode.sizeLabel);
    }
    if (episode.seeders != null) {
      addText(
        tr('做种 {0}', [episode.seeders]),
        style: episode.seeders == 0
            ? base.copyWith(color: errorColor, fontWeight: FontWeight.w700)
            : null,
      );
    }
    if (episode.leechers != null) {
      addText(tr('下载 {0}', [episode.leechers]));
    }
    if (episode.listedAt.isNotEmpty) {
      addText(episode.listedAt);
    }
    if (parts.isEmpty) return const SizedBox.shrink();
    return Text.rich(
      TextSpan(children: parts),
      maxLines: 1,
      overflow: TextOverflow.ellipsis,
    );
  }
}

class EpisodeFilterEmpty extends StatelessWidget {
  const EpisodeFilterEmpty({super.key, required this.details});

  final DramaDetails details;

  @override
  Widget build(BuildContext context) {
    final colors = Theme.of(context).colorScheme;
    return Container(
      padding: const EdgeInsets.symmetric(horizontal: 16, vertical: 26),
      decoration: BoxDecoration(
        color: colors.surfaceContainer,
        borderRadius: BorderRadius.circular(16),
      ),
      child: Column(
        mainAxisSize: MainAxisSize.min,
        children: [
          Icon(
            Icons.filter_alt_off_rounded,
            size: 28,
            color: colors.onSurfaceVariant,
          ),
          const SizedBox(height: 8),
          Text(
            tr('没有符合当前筛选的种子'),
            style: TextStyle(fontSize: 14, color: colors.onSurfaceVariant),
          ),
          const SizedBox(height: 4),
          TextButton(
            onPressed: details.clearEpisodeFilters,
            child: Text(tr('重置筛选')),
          ),
        ],
      ),
    );
  }
}
