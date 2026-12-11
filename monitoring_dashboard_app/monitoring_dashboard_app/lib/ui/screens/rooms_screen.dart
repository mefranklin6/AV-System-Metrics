import 'package:material_ui/material_ui.dart';
import 'package:provider/provider.dart';

import '../../state/live_state.dart';
import '../../state/settings_state.dart';
import '../../status/format.dart';
import '../../status/view.dart';
import '../clock.dart';
import '../widgets/common.dart';

/// Every room, grouped by building.
class RoomsScreen extends StatefulWidget {
  const RoomsScreen({super.key, required this.onOpenRoom, this.selected});

  final ValueChanged<String> onOpenRoom;
  final String? selected;

  @override
  State<RoomsScreen> createState() => _RoomsScreenState();
}

class _RoomsScreenState extends State<RoomsScreen> {
  String _query = '';
  RoomFilter _filter = RoomFilter.all;
  RoomSort _sort = RoomSort.attentionFirst;

  @override
  Widget build(BuildContext context) {
    final live = context.watch<LiveState>();
    if (!live.loaded) return LoadingOrError(error: live.error, onRetry: live.reload);
    final t = TimeText(
      context.watch<NowClock>().now,
      use24Hour: context.select<SettingsState, bool>((s) => s.use24Hour),
    );
    final rows = roomRows(
      live.clients,
      live.attention,
      query: _query,
      filter: _filter,
      sort: _sort,
    );
    final groups = byBuilding(rows);
    final offline = live.clients.values.where((c) => c.presence.state == 'offline').length;
    final cs = Theme.of(context).colorScheme;

    return ListView(
      padding: const EdgeInsets.all(16),
      children: [
        Heading('Rooms (${live.clients.length})'),
        const SizedBox(height: 4),
        Text(
          '${plural(offline, 'room')} offline. Showing ${rows.length}.',
          style: TextStyle(color: cs.onSurfaceVariant),
        ),
        const SizedBox(height: 12),
        Wrap(
          spacing: 12,
          runSpacing: 12,
          crossAxisAlignment: WrapCrossAlignment.center,
          children: [
            SizedBox(
              width: 280,
              child: SearchField(
                label: 'Search rooms or buildings',
                onChanged: (v) => setState(() => _query = v),
              ),
            ),
            SegmentedButton<RoomFilter>(
              segments: const [
                ButtonSegment(value: RoomFilter.all, label: Text('All')),
                ButtonSegment(value: RoomFilter.attention, label: Text('Needs attention')),
                ButtonSegment(value: RoomFilter.offline, label: Text('Offline')),
              ],
              selected: {_filter},
              onSelectionChanged: (s) => setState(() => _filter = s.single),
            ),
            DropdownMenu<RoomSort>(
              label: const Text('Order'),
              initialSelection: _sort,
              onSelected: (v) => setState(() => _sort = v ?? _sort),
              dropdownMenuEntries: const [
                DropdownMenuEntry(value: RoomSort.attentionFirst, label: 'Needs attention first'),
                DropdownMenuEntry(value: RoomSort.name, label: 'By name'),
              ],
            ),
          ],
        ),
        const SizedBox(height: 8),
        if (rows.isEmpty)
          const EmptyState(icon: Icons.search_off, text: 'No rooms match.')
        else
          for (final entry in groups.entries) ...[
            Padding(
              padding: const EdgeInsets.only(top: 16, bottom: 4),
              child: Heading('${entry.key} (${entry.value.length})', level: 2),
            ),
            Card(
              child: Column(
                children: [
                  for (final (i, row) in entry.value.indexed) ...[
                    if (i > 0) const Divider(),
                    RoomTile(
                      row: row,
                      time: t,
                      selected: row.name == widget.selected,
                      onTap: () => widget.onOpenRoom(row.name),
                    ),
                  ],
                ],
              ),
            ),
          ],
      ],
    );
  }
}

class RoomTile extends StatelessWidget {
  const RoomTile({
    super.key,
    required this.row,
    required this.time,
    required this.onTap,
    this.selected = false,
  });

  final RoomRow row;
  final TimeText time;
  final VoidCallback onTap;
  final bool selected;

  @override
  Widget build(BuildContext context) {
    final c = row.status;
    final d = c.devices;
    final devices = d.total == 0
        ? 'No devices reported'
        : '${plural(d.total, 'device')}${d.disconnected > 0 ? ', ${d.disconnected} disconnected' : ''}';
    return ListTile(
      selected: selected,
      onTap: onTap,
      title: Text(c.clientName, style: const TextStyle(fontWeight: FontWeight.w600)),
      subtitle: Padding(
        padding: const EdgeInsets.only(top: 4),
        child: Wrap(
          spacing: 8,
          runSpacing: 4,
          crossAxisAlignment: WrapCrossAlignment.center,
          children: [
            presenceChip(c.presence.state),
            if (row.needsAttention)
              StatusChip(
                label: plural(row.items.length, 'attention item'),
                icon: Icons.flag_outlined,
                tone: Tone.attention,
              ),
            Text(devices),
            Text('Last report ${time.ago(c.presence.lastSeenAt)}'),
          ],
        ),
      ),
      trailing: const Icon(Icons.chevron_right),
    );
  }
}
