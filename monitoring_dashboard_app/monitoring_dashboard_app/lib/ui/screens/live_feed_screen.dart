import 'package:material_ui/material_ui.dart';
import 'package:provider/provider.dart';

import '../../state/live_state.dart';
import '../../state/settings_state.dart';
import '../../status/format.dart';
import '../clock.dart';
import '../navigation.dart';
import '../widgets/common.dart';
import '../widgets/monitoring_list.dart';

class LiveFeedScreen extends StatefulWidget {
  const LiveFeedScreen({super.key, required this.onOpenRoom, required this.headingFocus});

  final OpenRoom onOpenRoom;
  final FocusNode headingFocus;

  @override
  State<LiveFeedScreen> createState() => _LiveFeedScreenState();
}

class _LiveFeedScreenState extends State<LiveFeedScreen> {
  String _query = '';

  @override
  Widget build(BuildContext context) {
    final live = context.watch<LiveState>();
    final time = TimeText(
      context.watch<NowClock>().now,
      use24Hour: context.select<SettingsState, bool>((s) => s.use24Hour),
    );
    final query = _query.trim().toLowerCase();
    final events = query.isEmpty
        ? live.feed
        : live.feed.where((event) {
            final text = activityText(event);
            return event.clientName.toLowerCase().contains(query) ||
                text.name.toLowerCase().contains(query) ||
                text.what.toLowerCase().contains(query);
          }).toList();

    return MonitoringList(
      title: 'Live feed',
      headingFocus: widget.headingFocus,
      controls: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          MonitoringFilters(
            children: [
              SearchField(
                label: 'Filter by room, device, or action',
                onChanged: (value) => setState(() => _query = value),
              ),
            ],
          ),
          const SizedBox(height: 8),
          const Text('Up to 500 events since connecting, newest first. Heartbeats are excluded.'),
        ],
      ),
      count: events.length,
      rowIndices: {for (final (index, event) in events.indexed) ObjectKey(event): index},
      rowBuilder: (context, index) {
        final event = events[index];
        final text = activityText(event);
        return RoomLink(
          key: ObjectKey(event),
          name: event.clientName,
          onOpen: widget.onOpenRoom,
          builder: (focus, open) => Column(
            children: [
              const Divider(height: 1),
              ListTile(
                focusNode: focus,
                onTap: open,
                title: IconLabel(
                  Icons.schedule,
                  '${time.clock(event.receivedAt)} · ${event.clientName}',
                ),
                subtitle: Text('${text.name} · ${text.what}'),
                trailing: const Icon(Icons.chevron_right),
              ),
            ],
          ),
        );
      },
      empty: EmptyState(
        icon: Icons.bolt,
        text: live.feed.isEmpty ? 'No events yet.' : 'No events match.',
      ),
    );
  }
}
