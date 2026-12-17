import 'package:avsm_client/avsm_client.dart';
import 'package:material_ui/material_ui.dart';
import 'package:provider/provider.dart';

import '../../state/live_state.dart';
import '../../state/settings_state.dart';
import '../../status/format.dart';
import '../../status/view.dart';
import '../clock.dart';
import '../navigation.dart';
import '../widgets/common.dart';
import '../widgets/monitoring_list.dart';

class AttentionScreen extends StatefulWidget {
  const AttentionScreen({super.key, required this.onOpenRoom, required this.headingFocus});

  final OpenRoom onOpenRoom;
  final FocusNode headingFocus;

  @override
  State<AttentionScreen> createState() => _AttentionScreenState();
}

class _AttentionScreenState extends State<AttentionScreen> {
  final _search = TextEditingController();
  String _kind = '';
  String _building = '';

  @override
  void dispose() {
    _search.dispose();
    super.dispose();
  }

  void _clear() {
    setState(() {
      _search.clear();
      _kind = '';
      _building = '';
    });
  }

  @override
  Widget build(BuildContext context) {
    final live = context.watch<LiveState>();
    if (!live.loaded) return LoadingOrError(error: live.error, onRetry: live.reload);
    final time = TimeText(
      context.watch<NowClock>().now,
      use24Hour: context.select<SettingsState, bool>((s) => s.use24Hour),
    );
    final buildings = {
      for (final item in live.attention) buildingOf(item.clientName),
      if (_building.isNotEmpty) _building,
    }.toList()..sort();
    final rows = attentionRows(
      live.attention,
      kind: _kind.isEmpty ? null : _kind,
      building: _building.isEmpty ? null : _building,
      query: _search.text,
    );
    final filtered = _kind.isNotEmpty || _building.isNotEmpty || _search.text.trim().isNotEmpty;
    final rooms = {for (final item in live.attention) item.clientName}.length;

    return MonitoringList(
      title: 'Needs attention (${live.attention.length})',
      headingFocus: widget.headingFocus,
      controls: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          MonitoringFilters(
            children: [
              SearchField(
                label: 'Search rooms and devices',
                controller: _search,
                onChanged: (_) => setState(() {}),
              ),
              MonitoringFilter(
                label: 'Issue type',
                value: _kind,
                options: {
                  '': 'All types',
                  for (final kind in AttentionKind.order) kind: kindLabel(kind),
                },
                onChanged: (value) => setState(() => _kind = value),
              ),
              MonitoringFilter(
                label: 'Building',
                value: _building,
                options: {
                  '': 'All buildings',
                  for (final building in buildings) building: building,
                },
                onChanged: (value) => setState(() => _building = value),
              ),
            ],
          ),
          const SizedBox(height: 8),
          Wrap(
            spacing: 12,
            crossAxisAlignment: WrapCrossAlignment.center,
            children: [
              Text(
                filtered
                    ? 'Showing ${rows.length} of ${live.attention.length} items.'
                    : '${plural(live.attention.length, 'item')} in ${plural(rooms, 'room')}.',
              ),
              if (filtered) TextButton(onPressed: _clear, child: const Text('Clear filters')),
            ],
          ),
        ],
      ),
      count: rows.length,
      rowIndices: {for (final (index, item) in rows.indexed) ValueKey(item.id): index},
      rowBuilder: (context, index) => AttentionRow(
        key: ValueKey(rows[index].id),
        item: rows[index],
        time: time,
        onOpenRoom: widget.onOpenRoom,
      ),
      empty: EmptyState(
        icon: live.attention.isEmpty ? Icons.task_alt : Icons.search_off,
        text: live.attention.isEmpty
            ? 'No open attention items.'
            : 'No attention items match the filters.',
      ),
    );
  }
}

class AttentionRow extends StatefulWidget {
  const AttentionRow({super.key, required this.item, required this.time, this.onOpenRoom});

  final AttentionItem item;
  final TimeText time;
  final OpenRoom? onOpenRoom;

  @override
  State<AttentionRow> createState() => _AttentionRowState();
}

class _AttentionRowState extends State<AttentionRow> {
  bool _expanded = false;

  @override
  Widget build(BuildContext context) {
    final item = widget.item;
    final time = widget.time;
    final facts = attentionFacts(item, time);
    final openRoom = widget.onOpenRoom;
    final since = item.facts.since;
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: [
        const Divider(height: 1),
        Padding(
          padding: const EdgeInsets.symmetric(vertical: 8),
          child: Column(
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [
              Heading(
                item.device == null ? item.clientName : '${item.clientName} · ${item.device}',
                level: openRoom == null ? 3 : 2,
              ),
              const SizedBox(height: 4),
              Wrap(
                spacing: 8,
                runSpacing: 4,
                crossAxisAlignment: WrapCrossAlignment.center,
                children: [
                  StatusChip(
                    label: kindLabel(item.kind),
                    icon: kindIcon(item.kind),
                    tone: kindTone(item.kind),
                  ),
                  Text(since == null ? 'Listed ${time.since(item.openedAt)}' : time.since(since)),
                ],
              ),
              Wrap(
                spacing: 8,
                children: [
                  if (openRoom != null)
                    RoomLink(
                      name: item.clientName,
                      onOpen: openRoom,
                      builder: (focus, open) => TextButton(
                        focusNode: focus,
                        onPressed: open,
                        child: IconLabel(Icons.meeting_room_outlined, 'Open ${item.clientName}'),
                      ),
                    ),
                  Semantics(
                    expanded: _expanded,
                    child: TextButton.icon(
                      onPressed: () => setState(() => _expanded = !_expanded),
                      icon: Icon(_expanded ? Icons.expand_less : Icons.expand_more),
                      label: Text(_expanded ? 'Hide issue details' : 'Issue details'),
                    ),
                  ),
                ],
              ),
              if (_expanded) ...[
                Text(item.summary),
                const SizedBox(height: 4),
                for (final fact in facts) Text(fact),
              ],
            ],
          ),
        ),
      ],
    );
  }
}
