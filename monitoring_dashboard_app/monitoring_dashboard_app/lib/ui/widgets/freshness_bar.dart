import 'package:avsm_client/avsm_client.dart';
import 'package:material_ui/material_ui.dart';
import 'package:provider/provider.dart';

import '../../state/live_state.dart';
import '../../state/settings_state.dart';
import '../../status/format.dart';
import '../clock.dart';
import 'common.dart';

/// Always visible: whether the data is live, when it was last confirmed,
/// and a control to pause updates (WCAG 2.2.2).
class FreshnessBar extends StatelessWidget {
  const FreshnessBar({super.key});

  @override
  Widget build(BuildContext context) {
    final live = context.watch<LiveState>();
    final now = context.watch<NowClock>().now;
    final t = TimeText(now, use24Hour: context.select<SettingsState, bool>((s) => s.use24Hour));
    final cs = Theme.of(context).colorScheme;

    final (chip, detail) = _describe(live, t);
    final engine = live.monitor;
    final serverNote = engine != null && engine.state == 'reconnecting'
        ? 'The server is reconnecting to its database; presence is not updated until it is back.'
        : null;

    return Material(
      color: cs.surfaceContainer,
      // Full width, so the bar reads as one strip above every screen.
      child: Container(
        width: double.infinity,
        padding: const EdgeInsets.symmetric(horizontal: 16, vertical: 6),
        child: Wrap(
          spacing: 12,
          runSpacing: 4,
          crossAxisAlignment: WrapCrossAlignment.center,
          children: [
            Semantics(liveRegion: true, container: true, child: chip),
            Text(detail, style: TextStyle(color: cs.onSurfaceVariant)),
            if (serverNote != null)
              Semantics(
                liveRegion: true,
                child: Text(serverNote, style: TextStyle(color: cs.onSurface)),
              ),
            live.paused
                ? FilledButton.tonalIcon(
                    onPressed: live.resume,
                    icon: const Icon(Icons.play_arrow),
                    label: const Text('Resume updates'),
                  )
                : OutlinedButton.icon(
                    onPressed: live.pause,
                    icon: const Icon(Icons.pause),
                    label: const Text('Pause updates'),
                  ),
          ],
        ),
      ),
    );
  }

  static (StatusChip, String) _describe(LiveState live, TimeText t) {
    if (live.paused) {
      final at = live.pausedAt;
      final waiting = live.waiting == 0
          ? 'no updates waiting'
          : '${plural(live.waiting, 'update')} waiting';
      return (
        const StatusChip(label: 'Paused', icon: Icons.pause_circle_outline, tone: Tone.attention),
        at == null ? waiting : 'Showing ${t.clockSeconds(at)}; $waiting',
      );
    }
    final heard = live.lastHeardAt;
    final updated = heard == null ? '' : 'Last server contact ${t.clockSeconds(heard)}';
    return switch (live.link) {
      LinkState.live => (
        const StatusChip(label: 'Live', icon: Icons.sensors, tone: Tone.good),
        updated,
      ),
      LinkState.connecting => (
        const StatusChip(label: 'Connecting…', icon: Icons.sync, tone: Tone.neutral),
        '',
      ),
      LinkState.reconnecting => (
        const StatusChip(label: 'Reconnecting…', icon: Icons.sync_disabled, tone: Tone.attention),
        heard == null
            ? ''
            : 'Last server contact ${t.clockSeconds(heard)}; showing the last known status',
      ),
      LinkState.signedOut || LinkState.stopped => (
        const StatusChip(label: 'Not connected', icon: Icons.cloud_off, tone: Tone.alert),
        '',
      ),
    };
  }
}
