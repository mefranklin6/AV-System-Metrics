import 'package:avsm_client/avsm_client.dart';
import 'package:material_ui/material_ui.dart';
import 'package:provider/provider.dart';

import '../../state/live_state.dart';
import '../../state/settings_state.dart';
import '../../status/format.dart';
import '../clock.dart';
import '../navigation.dart';
import '../widgets/common.dart';
import 'attention_screen.dart';

class RoomDetailPane extends StatelessWidget {
  const RoomDetailPane({super.key, required this.name, required this.header});

  final String name;
  final Widget header;

  @override
  Widget build(BuildContext context) {
    final live = context.watch<LiveState>();
    final view = live.room(name);
    final time = TimeText(
      context.watch<NowClock>().now,
      use24Hour: context.select<SettingsState, bool>((s) => s.use24Hour),
    );

    if (view == null || (view.loading && view.client == null)) {
      return ListView(
        primary: false,
        children: [
          header,
          const Center(child: CircularProgressIndicator(semanticsLabel: 'Loading room')),
        ],
      );
    }
    final room = view.client;
    if (room == null) {
      final error = view.error;
      return Semantics(
        liveRegion: true,
        child: EmptyState(
          icon: Icons.meeting_room_outlined,
          text: error?.kind == ApiErrorKind.notFound
              ? 'The server has no live status for $name. It has not reported recently.'
              : (error?.message ?? 'Could not load the room.'),
        ),
      );
    }

    final items = live.attention.where((item) => item.clientName == name).toList();
    final devices = view.devices;
    final disconnected = devices
        .where((device) => device.connection?.state == 'Disconnected')
        .length;
    final presence = room.presence;
    final theme = Theme.of(context);

    return CustomScrollView(
      primary: false,
      slivers: [
        SliverToBoxAdapter(child: header),
        SliverPadding(
          padding: const EdgeInsets.fromLTRB(16, 4, 16, 0),
          sliver: SliverList.list(
            children: [
              Text(
                '${presenceLabel(presence.state)}. '
                '${plural(devices.length, 'device')}${disconnected > 0 ? ', $disconnected disconnected' : ''}. '
                '${items.isEmpty ? 'No attention items.' : '${plural(items.length, 'attention item')}.'}',
                style: theme.textTheme.bodyLarge,
              ),
              IconLabel(Icons.schedule, 'Last report ${time.clockAgo(presence.lastSeenAt)}'),
              const SizedBox(height: 8),
              Wrap(
                spacing: 8,
                runSpacing: 4,
                crossAxisAlignment: WrapCrossAlignment.center,
                children: [
                  const Text('System power'),
                  powerChip(room.systemPower),
                  if (room.systemPower != null) Text(time.since(room.systemPower!.since)),
                ],
              ),
              if (room.mainSource case final source?) ...[
                const SizedBox(height: 4),
                Wrap(
                  spacing: 8,
                  runSpacing: 4,
                  crossAxisAlignment: WrapCrossAlignment.center,
                  children: [
                    const Text('Main display source'),
                    IconLabel(Icons.input, source.state),
                    Text(time.since(source.since)),
                  ],
                ),
              ],
              if (items.isNotEmpty) ...[
                const SizedBox(height: 16),
                const Heading('Attention items', level: 2),
              ],
            ],
          ),
        ),
        SliverPadding(
          padding: const EdgeInsets.symmetric(horizontal: 16),
          sliver: SliverList.builder(
            itemCount: items.length,
            itemBuilder: (context, index) =>
                AttentionRow(key: ValueKey(items[index].id), item: items[index], time: time),
          ),
        ),
        SliverToBoxAdapter(
          child: Padding(
            padding: const EdgeInsets.fromLTRB(16, 16, 16, 8),
            child: Heading('Devices (${devices.length})', level: 2),
          ),
        ),
        SliverPadding(
          padding: const EdgeInsets.symmetric(horizontal: 16),
          sliver: devices.isEmpty
              ? const SliverToBoxAdapter(child: Text('No devices reported.'))
              : SliverList.builder(
                  itemCount: devices.length,
                  itemBuilder: (context, index) => Column(
                    children: [
                      const Divider(height: 1),
                      _DeviceRow(device: devices[index], time: time),
                    ],
                  ),
                ),
        ),
        const SliverToBoxAdapter(
          child: Padding(
            padding: EdgeInsets.fromLTRB(16, 16, 16, 8),
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                Heading('Recent events', level: 2),
                Text('Newest first, from the last 24 hours. Heartbeats are excluded.'),
              ],
            ),
          ),
        ),
        SliverPadding(
          padding: const EdgeInsets.symmetric(horizontal: 16),
          sliver: view.events.isEmpty
              ? const SliverToBoxAdapter(child: Text('No events in the last 24 hours.'))
              : SliverList.builder(
                  itemCount: view.events.length,
                  itemBuilder: (context, index) {
                    final event = view.events[index];
                    final text = activityText(event);
                    return Column(
                      children: [
                        const Divider(height: 1),
                        ListTile(
                          title: Text('${text.name}: ${text.what}'),
                          subtitle: Text(time.clock(event.at)),
                        ),
                      ],
                    );
                  },
                ),
        ),
        SliverToBoxAdapter(
          child: Padding(
            padding: const EdgeInsets.fromLTRB(16, 12, 16, 16),
            child: ExpansionTile(
              title: const Text('Room information'),
              tilePadding: EdgeInsets.zero,
              childrenPadding: const EdgeInsets.only(bottom: 12),
              expandedCrossAxisAlignment: CrossAxisAlignment.start,
              expandedAlignment: AlignmentDirectional.centerStart,
              children: [
                Text(intervalText(presence.heartbeatIntervalSeconds, presence.intervalSource)),
                Text(
                  'Shown as offline after '
                  '${formatPeriod(Duration(seconds: presence.offlineAfterSeconds))} without a report.',
                ),
                if (presence.lastHeartbeatAt != null)
                  Text('Last heartbeat ${time.clockAgo(presence.lastHeartbeatAt!)}'),
                if (room.clientVersion != null) Text('Client: ${room.clientVersion}'),
                if (room.programStart != null)
                  Text('Program started ${time.clock(room.programStart!)}'),
              ],
            ),
          ),
        ),
      ],
    );
  }
}

class _DeviceRow extends StatelessWidget {
  const _DeviceRow({required this.device, required this.time});

  final DeviceStatus device;
  final TimeText time;

  @override
  Widget build(BuildContext context) {
    final muted = TextStyle(color: Theme.of(context).colorScheme.onSurfaceVariant);
    return Padding(
      padding: const EdgeInsets.symmetric(horizontal: 16, vertical: 12),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Text(device.name, style: const TextStyle(fontWeight: FontWeight.w600)),
          const SizedBox(height: 4),
          Wrap(
            spacing: 8,
            runSpacing: 4,
            crossAxisAlignment: WrapCrossAlignment.center,
            children: [
              const Text('Connection:'),
              connectionChip(device.connection),
              const Text('Power:'),
              powerChip(device.power),
            ],
          ),
          Text('Connection ${stateText(device.connection, time)}', style: muted),
          if (device.power case final power?)
            Text('Power ${time.since(power.since)}', style: muted),
          if (device.changesInWindow > 0)
            Text(
              '${plural(device.changesInWindow, 'connection change')} in the server\'s repeated-changes window',
              style: muted,
            ),
        ],
      ),
    );
  }
}

class RoomDetailPage extends StatelessWidget {
  const RoomDetailPage({
    super.key,
    required this.name,
    required this.origin,
    required this.freshness,
    required this.onBack,
  });

  final String name;
  final AppTab origin;
  final Widget freshness;
  final VoidCallback onBack;

  @override
  Widget build(BuildContext context) => PageTitle(
    page: name,
    child: Scaffold(
      body: SafeArea(
        child: Column(
          children: [
            freshness,
            Align(
              alignment: AlignmentDirectional.centerStart,
              child: Padding(
                padding: const EdgeInsets.symmetric(horizontal: 16),
                child: TextButton.icon(
                  onPressed: onBack,
                  icon: const Icon(Icons.arrow_back),
                  label: Text('Back to ${origin.label}'),
                ),
              ),
            ),
            Expanded(
              child: Center(
                child: ConstrainedBox(
                  constraints: const BoxConstraints(maxWidth: 1040),
                  child: RoomDetailPane(
                    name: name,
                    header: Padding(
                      padding: const EdgeInsets.fromLTRB(16, 4, 16, 8),
                      child: Focus(autofocus: true, skipTraversal: true, child: Heading(name)),
                    ),
                  ),
                ),
              ),
            ),
          ],
        ),
      ),
    ),
  );
}
