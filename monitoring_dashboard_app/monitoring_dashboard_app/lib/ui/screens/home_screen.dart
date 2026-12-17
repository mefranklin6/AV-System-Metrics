import 'package:avsm_client/avsm_client.dart';
import 'package:material_ui/material_ui.dart';
import 'package:provider/provider.dart';

import '../../state/live_state.dart';
import '../../status/format.dart';
import '../navigation.dart';
import '../widgets/common.dart';

class HomeScreen extends StatelessWidget {
  const HomeScreen({super.key, required this.onNavigate});

  final ValueChanged<AppTab> onNavigate;

  @override
  Widget build(BuildContext context) {
    final live = context.watch<LiveState>();
    if (!live.loaded) return LoadingOrError(error: live.error, onRetry: live.reload);

    final rooms = live.clients.values;
    final online = rooms.where((room) => room.presence.state == 'online').length;
    final offline = rooms.where((room) => room.presence.state == 'offline').length;
    final devices = rooms.fold(0, (total, room) => total + room.devices.total);
    final disconnected = rooms.fold(0, (total, room) => total + room.devices.disconnected);
    final colors = Theme.of(context).colorScheme;
    final issues = live.attention;
    final affectedRooms = issues.map((issue) => issue.clientName).toSet().length;
    final counts = <String, int>{};
    for (final issue in issues) {
      counts.update(issue.kind, (count) => count + 1, ifAbsent: () => 1);
    }
    final kinds = [
      for (final kind in AttentionKind.order)
        if (counts.containsKey(kind)) kind,
      for (final kind in counts.keys)
        if (!AttentionKind.order.contains(kind)) kind,
    ];

    return ListView(
      primary: false,
      padding: const EdgeInsets.all(16),
      children: [
        const Heading('Overview'),
        const SizedBox(height: 16),
        LayoutBuilder(
          builder: (context, constraints) {
            const gap = 12.0;
            final wide = constraints.maxWidth >= 640;
            final width = wide ? (constraints.maxWidth - gap) / 2 : constraints.maxWidth;
            return Wrap(
              spacing: gap,
              runSpacing: gap,
              children: [
                SizedBox(
                  width: width,
                  child: _OverviewCard(
                    title: 'Room status',
                    summary: plural(rooms.length, 'room'),
                    actionIcon: Icons.meeting_room_outlined,
                    details: [
                      _RoomStatusBar(
                        label: '$online online',
                        count: online,
                        total: rooms.length,
                        icon: Icons.check_circle_outline,
                        color: colors.primary,
                      ),
                      _RoomStatusBar(
                        label: '$offline offline',
                        count: offline,
                        total: rooms.length,
                        icon: Icons.cloud_off,
                        color: colors.error,
                      ),
                      _RoomStatusBar(
                        label: '${rooms.length - online - offline} with unknown presence',
                        count: rooms.length - online - offline,
                        total: rooms.length,
                        icon: Icons.help_outline,
                        color: colors.onSurfaceVariant,
                      ),
                      const SizedBox(height: 8),
                      IconLabel(
                        Icons.devices_outlined,
                        '${plural(devices, 'device')} reported · $disconnected disconnected',
                      ),
                    ],
                    actionLabel: 'View rooms',
                    onOpen: () => onNavigate(AppTab.rooms),
                  ),
                ),
                SizedBox(
                  width: width,
                  child: _OverviewCard(
                    title: 'Open issues',
                    actionIcon: Icons.flag_outlined,
                    summary:
                        '${plural(issues.length, 'issue')} in ${plural(affectedRooms, 'room')}',
                    details: [
                      for (final kind in kinds)
                        IconLabel(kindIcon(kind), '${kindLabel(kind)} (${counts[kind]})'),
                    ],
                    actionLabel: 'View attention',
                    onOpen: () => onNavigate(AppTab.attention),
                  ),
                ),
              ],
            );
          },
        ),
      ],
    );
  }
}

/// Each bar uses the number of rooms as the same full-width scale.
class _RoomStatusBar extends StatelessWidget {
  const _RoomStatusBar({
    required this.label,
    required this.count,
    required this.total,
    required this.icon,
    required this.color,
  });

  final String label;
  final int count;
  final int total;
  final IconData icon;
  final Color color;

  @override
  Widget build(BuildContext context) => Padding(
    padding: const EdgeInsets.only(bottom: 10),
    child: Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: [
        IconLabel(icon, label),
        const SizedBox(height: 4),
        ExcludeSemantics(
          child: ClipRRect(
            borderRadius: BorderRadius.circular(4),
            child: LinearProgressIndicator(
              value: total == 0 ? 0 : count / total,
              minHeight: 8,
              trackGap: 0,
              stopIndicatorRadius: 0,
              color: color,
              backgroundColor: Theme.of(context).colorScheme.surfaceContainerHighest,
            ),
          ),
        ),
      ],
    ),
  );
}

class _OverviewCard extends StatelessWidget {
  const _OverviewCard({
    required this.title,
    required this.summary,
    required this.details,
    required this.actionIcon,
    required this.actionLabel,
    required this.onOpen,
  });

  final String title;
  final String summary;
  final List<Widget> details;
  final IconData actionIcon;
  final String actionLabel;
  final VoidCallback onOpen;

  @override
  Widget build(BuildContext context) => Card(
    margin: EdgeInsets.zero,
    child: Padding(
      padding: const EdgeInsets.all(16),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Heading(title, level: 2),
          const SizedBox(height: 4),
          Text(summary, style: Theme.of(context).textTheme.headlineSmall),
          const SizedBox(height: 8),
          ...details,
          const SizedBox(height: 8),
          TextButton.icon(onPressed: onOpen, icon: Icon(actionIcon), label: Text(actionLabel)),
        ],
      ),
    ),
  );
}
