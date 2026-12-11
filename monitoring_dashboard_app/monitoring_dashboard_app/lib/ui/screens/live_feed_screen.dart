import 'package:material_ui/material_ui.dart';
import 'package:provider/provider.dart';

import '../../state/live_state.dart';
import '../../state/settings_state.dart';
import '../../status/format.dart';
import '../clock.dart';
import '../widgets/common.dart';

/// Every event the server accepts (heartbeats excluded), as it arrives.
class LiveFeedScreen extends StatefulWidget {
  const LiveFeedScreen({super.key, required this.onOpenRoom});

  final ValueChanged<String> onOpenRoom;

  @override
  State<LiveFeedScreen> createState() => _LiveFeedScreenState();
}

class _LiveFeedScreenState extends State<LiveFeedScreen> {
  String _query = '';

  @override
  Widget build(BuildContext context) {
    final live = context.watch<LiveState>();
    final t = TimeText(
      context.watch<NowClock>().now,
      use24Hour: context.select<SettingsState, bool>((s) => s.use24Hour),
    );
    final q = _query.trim().toLowerCase();
    final events = q.isEmpty
        ? live.feed
        : live.feed
              .where(
                (e) =>
                    e.clientName.toLowerCase().contains(q) ||
                    e.metric.toLowerCase().contains(q) ||
                    e.action.toLowerCase().contains(q),
              )
              .toList();
    final muted = TextStyle(color: Theme.of(context).colorScheme.onSurfaceVariant);

    return ListView(
      padding: const EdgeInsets.all(16),
      children: [
        const Heading('Live feed'),
        const SizedBox(height: 4),
        Text(
          'Events received since the dashboard connected, newest first (at most 500). '
          'Heartbeats are not shown.',
          style: muted,
        ),
        const SizedBox(height: 12),
        SizedBox(
          width: 320,
          child: SearchField(
            label: 'Filter by room, device, or action',
            onChanged: (v) => setState(() => _query = v),
          ),
        ),
        const SizedBox(height: 12),
        if (events.isEmpty)
          EmptyState(
            icon: Icons.bolt,
            text: live.feed.isEmpty ? 'No events yet.' : 'No events match.',
          )
        else
          Card(
            child: Column(
              children: [
                for (final (i, e) in events.indexed) ...[
                  if (i > 0) const Divider(),
                  ListTile(
                    title: Text('${e.clientName}: ${e.metric}'),
                    subtitle: Text('${e.action} · ${t.clock(e.receivedAt)}'),
                    trailing: const Icon(Icons.chevron_right),
                    onTap: () => widget.onOpenRoom(e.clientName),
                  ),
                ],
              ],
            ),
          ),
      ],
    );
  }
}
