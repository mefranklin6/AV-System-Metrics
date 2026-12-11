import 'package:avsm_client/avsm_client.dart';
import 'package:material_ui/material_ui.dart';
import 'package:provider/provider.dart';

import '../../state/live_state.dart';
import '../../state/settings_state.dart';
import '../../status/format.dart';
import '../clock.dart';
import '../widgets/common.dart';
import 'attention_screen.dart';

/// One room: presence, devices, attention items, and recent events. Opens
/// the room on the server's stream while shown.
class RoomDetailPane extends StatefulWidget {
  const RoomDetailPane({super.key, required this.name, this.onClose});

  final String name;

  /// Shown as a close button beside the list on wide screens.
  final VoidCallback? onClose;

  @override
  State<RoomDetailPane> createState() => _RoomDetailPaneState();
}

class _RoomDetailPaneState extends State<RoomDetailPane> {
  late final LiveState _live = context.read<LiveState>();

  @override
  void initState() {
    super.initState();
    _live.openRoom(widget.name);
  }

  @override
  void didUpdateWidget(RoomDetailPane old) {
    super.didUpdateWidget(old);
    if (old.name != widget.name) {
      _live.closeRoom(old.name);
      _live.openRoom(widget.name);
    }
  }

  @override
  void dispose() {
    _live.closeRoom(widget.name);
    super.dispose();
  }

  @override
  Widget build(BuildContext context) {
    final live = context.watch<LiveState>();
    final view = live.room(widget.name);
    final t = TimeText(
      context.watch<NowClock>().now,
      use24Hour: context.select<SettingsState, bool>((s) => s.use24Hour),
    );
    final items = live.attention.where((a) => a.clientName == widget.name).toList();
    final theme = Theme.of(context);
    final muted = TextStyle(color: theme.colorScheme.onSurfaceVariant);

    final header = Padding(
      padding: const EdgeInsetsDirectional.only(start: 16, end: 8, top: 8),
      child: Row(
        children: [
          Expanded(child: Heading(widget.name)),
          if (widget.onClose != null)
            IconButton(
              tooltip: 'Close ${widget.name}',
              onPressed: widget.onClose,
              icon: const Icon(Icons.close),
            ),
        ],
      ),
    );

    // The heading and close button stay in place; the content scrolls.
    Widget page(List<Widget> children) => Column(
      crossAxisAlignment: CrossAxisAlignment.stretch,
      children: [
        header,
        Expanded(
          child: ListView(padding: const EdgeInsets.all(16), children: children),
        ),
      ],
    );

    if (view == null || (view.loading && view.client == null)) {
      return page(const [
        SizedBox(height: 8),
        Center(child: CircularProgressIndicator(semanticsLabel: 'Loading room')),
      ]);
    }
    final error = view.error;
    if (view.client == null) {
      return page([
        Semantics(
          liveRegion: true,
          child: Text(
            error?.kind == ApiErrorKind.notFound
                ? 'The server has no live status for ${widget.name}. It has not reported recently.'
                : (error?.message ?? 'Could not load the room.'),
          ),
        ),
      ]);
    }
    final c = view.client!;
    final devices = view.devices;
    final disconnected = devices.where((d) => d.connection?.state == 'Disconnected').length;

    return page([
      // A text summary first, so the page makes sense without the lists.
      Text(
        '${presenceLabel(c.presence.state)}. '
        '${plural(devices.length, 'device')}${disconnected > 0 ? ', $disconnected disconnected' : ''}. '
        '${items.isEmpty ? 'No attention items.' : '${plural(items.length, 'attention item')}.'}',
        style: theme.textTheme.bodyLarge,
      ),
      const SizedBox(height: 16),
      Card(
        child: Padding(
          padding: const EdgeInsets.all(16),
          child: Column(
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [
              const Heading('Room', level: 2),
              const SizedBox(height: 8),
              Wrap(
                spacing: 8,
                runSpacing: 4,
                children: [
                  presenceChip(c.presence.state),
                  Text('Last report ${t.clockAgo(c.presence.lastSeenAt)}'),
                ],
              ),
              const SizedBox(height: 4),
              Text(
                '${intervalText(c.presence.heartbeatIntervalSeconds, c.presence.intervalSource)}. '
                'Shown as offline after ${formatPeriod(Duration(seconds: c.presence.offlineAfterSeconds))} without a report.',
                style: muted,
              ),
              if (c.presence.lastHeartbeatAt != null)
                Text('Last heartbeat ${t.clockAgo(c.presence.lastHeartbeatAt!)}', style: muted),
              const SizedBox(height: 8),
              Wrap(
                spacing: 8,
                runSpacing: 4,
                crossAxisAlignment: WrapCrossAlignment.center,
                children: [
                  const Text('System power:'),
                  powerChip(c.systemPower),
                  if (c.systemPower != null) Text(t.since(c.systemPower!.since), style: muted),
                ],
              ),
              if (c.clientVersion != null) Text('Client: ${c.clientVersion}', style: muted),
              if (c.programStart != null)
                Text('Program started ${t.clock(c.programStart!)}', style: muted),
            ],
          ),
        ),
      ),
      if (items.isNotEmpty) ...[
        const SizedBox(height: 16),
        const Heading('Attention items', level: 2),
        const SizedBox(height: 8),
        for (final item in items) ...[
          AttentionCard(item: item, time: t),
          const SizedBox(height: 8),
        ],
      ],
      const SizedBox(height: 16),
      Heading('Devices (${devices.length})', level: 2),
      const SizedBox(height: 8),
      if (devices.isEmpty)
        Text('No devices reported.', style: muted)
      else
        Card(
          child: Column(
            children: [
              for (final (i, d) in devices.indexed) ...[
                if (i > 0) const Divider(),
                _DeviceRow(device: d, time: t),
              ],
            ],
          ),
        ),
      const SizedBox(height: 16),
      const Heading('Recent events', level: 2),
      Text('Newest first, from the last 24 hours. Heartbeats are not shown.', style: muted),
      const SizedBox(height: 8),
      if (view.events.isEmpty)
        Text('No events in the last 24 hours.', style: muted)
      else
        Card(
          child: Column(
            children: [
              for (final (i, e) in view.events.indexed) ...[
                if (i > 0) const Divider(),
                ListTile(
                  title: Text('${e.metric}: ${e.action}'),
                  subtitle: Text(t.clock(e.eventTimestamp)),
                ),
              ],
            ],
          ),
        ),
    ]);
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
          if (device.power != null) Text('Power ${stateText(device.power, time)}', style: muted),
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

/// The room as its own page, on narrow screens.
class RoomDetailPage extends StatelessWidget {
  const RoomDetailPage({super.key, required this.name, required this.freshness});

  final String name;
  final Widget freshness;

  @override
  Widget build(BuildContext context) => PageTitle(
    page: name,
    child: Scaffold(
      appBar: AppBar(title: Text(name)),
      body: Column(
        children: [
          freshness,
          Expanded(child: RoomDetailPane(name: name)),
        ],
      ),
    ),
  );
}
