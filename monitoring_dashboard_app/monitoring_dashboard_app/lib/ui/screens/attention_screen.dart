import 'package:avsm_client/avsm_client.dart';
import 'package:material_ui/material_ui.dart';
import 'package:provider/provider.dart';

import '../../state/live_state.dart';
import '../../state/settings_state.dart';
import '../../status/format.dart';
import '../../status/view.dart';
import '../clock.dart';
import '../widgets/common.dart';

/// Open attention items: what the data shows that someone may want to look
/// at. Filterable by kind, building, and name.
class AttentionScreen extends StatefulWidget {
  const AttentionScreen({super.key, required this.onOpenRoom});

  final ValueChanged<String> onOpenRoom;

  @override
  State<AttentionScreen> createState() => _AttentionScreenState();
}

class _AttentionScreenState extends State<AttentionScreen> {
  String? _kind;
  String? _building;
  String _query = '';

  @override
  Widget build(BuildContext context) {
    final live = context.watch<LiveState>();
    if (!live.loaded) return LoadingOrError(error: live.error, onRetry: live.reload);
    final t = TimeText(
      context.watch<NowClock>().now,
      use24Hour: context.select<SettingsState, bool>((s) => s.use24Hour),
    );
    final buildings = {for (final a in live.attention) buildingOf(a.clientName)}.toList()..sort();
    if (_building != null && !buildings.contains(_building)) buildings.add(_building!);
    final rows = attentionRows(live.attention, kind: _kind, building: _building, query: _query);
    final filtered = _kind != null || _building != null || _query.isNotEmpty;

    return ListView(
      padding: const EdgeInsets.all(16),
      children: [
        Heading('Needs attention (${live.attention.length})'),
        const SizedBox(height: 4),
        Text(
          filtered
              ? 'Showing ${rows.length} of ${live.attention.length}.'
              : _summary(live.attention),
          style: TextStyle(color: Theme.of(context).colorScheme.onSurfaceVariant),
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
                label: 'Search rooms and devices',
                onChanged: (v) => setState(() => _query = v),
              ),
            ),
            DropdownMenu<String?>(
              label: const Text('Kind'),
              initialSelection: _kind,
              onSelected: (v) => setState(() => _kind = v),
              dropdownMenuEntries: [
                const DropdownMenuEntry(value: null, label: 'All kinds'),
                for (final k in AttentionKind.order)
                  DropdownMenuEntry(value: k, label: kindLabel(k)),
              ],
            ),
            DropdownMenu<String?>(
              label: const Text('Building'),
              initialSelection: _building,
              onSelected: (v) => setState(() => _building = v),
              dropdownMenuEntries: [
                const DropdownMenuEntry(value: null, label: 'All buildings'),
                for (final b in buildings) DropdownMenuEntry(value: b, label: b),
              ],
            ),
          ],
        ),
        const SizedBox(height: 16),
        if (rows.isEmpty)
          EmptyState(
            icon: Icons.task_alt,
            text: live.attention.isEmpty
                ? 'Nothing needs attention.'
                : 'No attention items match the filters.',
          )
        else
          for (final item in rows) ...[
            AttentionCard(
              item: item,
              time: t,
              onOpenRoom: () => widget.onOpenRoom(item.clientName),
            ),
            const SizedBox(height: 12),
          ],
      ],
    );
  }

  static String _summary(List<AttentionItem> items) {
    if (items.isEmpty) return 'Every room is reporting and no device is disconnected.';
    final rooms = {for (final i in items) i.clientName}.length;
    return '${plural(items.length, 'item')} in ${plural(rooms, 'room')}.';
  }
}

/// One attention item: the server's summary, the facts in local time, and
/// a link to the room.
class AttentionCard extends StatelessWidget {
  const AttentionCard({super.key, required this.item, required this.time, this.onOpenRoom});

  final AttentionItem item;
  final TimeText time;
  final VoidCallback? onOpenRoom;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final title = item.device == null ? item.clientName : '${item.device} in ${item.clientName}';
    return Card(
      child: Padding(
        padding: const EdgeInsets.all(16),
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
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
                Heading(title, level: 2),
              ],
            ),
            const SizedBox(height: 8),
            Text(item.summary, style: theme.textTheme.bodyLarge),
            const SizedBox(height: 4),
            for (final line in attentionFacts(item, time))
              Text(line, style: TextStyle(color: theme.colorScheme.onSurfaceVariant)),
            if (onOpenRoom != null) ...[
              const SizedBox(height: 8),
              Align(
                alignment: AlignmentDirectional.centerStart,
                child: TextButton.icon(
                  onPressed: onOpenRoom,
                  icon: const Icon(Icons.meeting_room_outlined),
                  label: Text('Open ${item.clientName}'),
                ),
              ),
            ],
          ],
        ),
      ),
    );
  }
}
