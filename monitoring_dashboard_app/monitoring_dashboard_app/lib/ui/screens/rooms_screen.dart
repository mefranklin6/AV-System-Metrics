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

class RoomsScreen extends StatefulWidget {
  const RoomsScreen({super.key, required this.onOpenRoom, required this.headingFocus});

  final OpenRoom onOpenRoom;
  final FocusNode headingFocus;

  @override
  State<RoomsScreen> createState() => _RoomsScreenState();
}

class _RoomsScreenState extends State<RoomsScreen> {
  String _query = '';
  RoomFilter _filter = RoomFilter.all;
  RoomSort _sort = RoomSort.attentionFirst;
  final _collapsed = <String>{};
  final _collapsedMatches = <String>{};

  @override
  Widget build(BuildContext context) {
    final live = context.watch<LiveState>();
    if (!live.loaded) return LoadingOrError(error: live.error, onRetry: live.reload);
    final time = TimeText(
      context.watch<NowClock>().now,
      use24Hour: context.select<SettingsState, bool>((s) => s.use24Hour),
    );
    final rooms = roomRows(
      live.clients,
      live.attention,
      query: _query,
      filter: _filter,
      sort: _sort,
    );
    final filtering = _query.trim().isNotEmpty || _filter != RoomFilter.all;
    final collapsed = filtering ? _collapsedMatches : _collapsed;
    final buildings = byBuilding(rooms);
    final rows = <Object>[
      for (final group in buildings.entries) ...[
        group,
        if (!collapsed.contains(group.key)) ...group.value,
      ],
    ];
    final offline = live.clients.values.where((c) => c.presence.state == 'offline').length;
    final visibleRooms = rows.whereType<RoomRow>().length;

    return MonitoringList(
      title: 'Rooms (${live.clients.length})',
      headingFocus: widget.headingFocus,
      controls: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          MonitoringFilters(
            children: [
              SearchField(
                label: 'Search rooms or buildings',
                onChanged: (value) => setState(() {
                  _query = value;
                  _collapsedMatches.clear();
                }),
              ),
              MonitoringFilter(
                label: 'Status',
                value: _filter,
                options: const {
                  RoomFilter.all: 'All rooms',
                  RoomFilter.attention: 'Needs attention',
                  RoomFilter.offline: 'Offline',
                },
                onChanged: (value) => setState(() {
                  _filter = value;
                  _collapsedMatches.clear();
                }),
              ),
              MonitoringFilter(
                label: 'Order',
                value: _sort,
                options: const {
                  RoomSort.attentionFirst: 'Needs attention first',
                  RoomSort.name: 'By name',
                },
                onChanged: (value) => setState(() => _sort = value),
              ),
            ],
          ),
          const SizedBox(height: 8),
          Text('${plural(offline, 'room')} offline. Showing $visibleRooms.'),
          if (buildings.isNotEmpty)
            Wrap(
              spacing: 8,
              children: [
                TextButton.icon(
                  onPressed: buildings.keys.any(collapsed.contains)
                      ? () => setState(() => collapsed.removeAll(buildings.keys))
                      : null,
                  icon: const Icon(Icons.unfold_more),
                  label: const Text('Expand all'),
                ),
                TextButton.icon(
                  onPressed: buildings.keys.every(collapsed.contains)
                      ? null
                      : () => setState(() => collapsed.addAll(buildings.keys)),
                  icon: const Icon(Icons.unfold_less),
                  label: const Text('Collapse all'),
                ),
              ],
            ),
        ],
      ),
      count: rows.length,
      rowIndices: {for (final (index, row) in rows.indexed) _rowKey(row): index},
      rowBuilder: (context, index) {
        final row = rows[index];
        if (row is MapEntry<String, List<RoomRow>>) {
          final expanded = !collapsed.contains(row.key);
          return Semantics(
            key: _rowKey(row),
            header: true,
            headingLevel: 2,
            expanded: expanded,
            child: ListTile(
              title: Text(
                '${row.key} (${row.value.length})',
                style: Theme.of(context).textTheme.titleMedium,
              ),
              leading: const Icon(Icons.apartment_outlined),
              trailing: Icon(expanded ? Icons.expand_less : Icons.expand_more),
              onTap: () => setState(() {
                if (expanded) {
                  collapsed.add(row.key);
                } else {
                  collapsed.remove(row.key);
                }
              }),
            ),
          );
        }
        final room = row as RoomRow;
        return RoomLink(
          key: _rowKey(room),
          name: room.name,
          onOpen: widget.onOpenRoom,
          builder: (focus, open) => _RoomTile(room: room, time: time, focus: focus, open: open),
        );
      },
      empty: EmptyState(
        icon: Icons.search_off,
        text: live.clients.isEmpty ? 'No rooms have reported yet.' : 'No rooms match.',
      ),
    );
  }

  Key _rowKey(Object row) => switch (row) {
    RoomRow(:final name) => ValueKey(name),
    MapEntry<String, List<RoomRow>>(:final key) => ValueKey((key,)),
    _ => throw ArgumentError.value(row),
  };
}

class _RoomTile extends StatelessWidget {
  const _RoomTile({
    required this.room,
    required this.time,
    required this.focus,
    required this.open,
  });

  final RoomRow room;
  final TimeText time;
  final FocusNode focus;
  final VoidCallback open;

  @override
  Widget build(BuildContext context) {
    final status = room.status;
    final devices = status.devices;
    final deviceCount = devices.total == 0
        ? 'No devices reported'
        : '${plural(devices.total, 'device')}${devices.disconnected > 0 ? ', ${devices.disconnected} disconnected' : ''}';
    return Column(
      children: [
        const Divider(height: 1),
        ListTile(
          focusNode: focus,
          onTap: open,
          title: Text(room.name, style: Theme.of(context).textTheme.titleMedium),
          subtitle: Padding(
            padding: const EdgeInsets.only(top: 4),
            child: Wrap(
              spacing: 8,
              runSpacing: 4,
              crossAxisAlignment: WrapCrossAlignment.center,
              children: [
                presenceChip(status.presence.state),
                powerChip(status.systemPower, system: true),
                if (status.mainSource case final source?)
                  IconLabel(Icons.input, 'Source: ${source.state}'),
                if (room.needsAttention)
                  StatusChip(
                    label: plural(room.items.length, 'attention item'),
                    icon: Icons.flag_outlined,
                    tone: Tone.attention,
                  ),
                IconLabel(Icons.devices_outlined, deviceCount),
                IconLabel(Icons.schedule, 'Last report ${time.ago(status.presence.lastSeenAt)}'),
              ],
            ),
          ),
          trailing: const Icon(Icons.chevron_right),
        ),
      ],
    );
  }
}
