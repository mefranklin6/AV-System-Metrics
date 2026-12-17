import 'package:avsm_client/avsm_client.dart';
import 'package:material_ui/material_ui.dart';

/// A page or section title exposed to assistive technology as a heading.
class Heading extends StatelessWidget {
  const Heading(this.text, {super.key, this.level = 1});

  final String text;

  /// 1 for the page title, 2 for sections, 3 for subsections.
  final int level;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context).textTheme;
    // Its own node, so a card around it cannot merge it into other text.
    return Semantics(
      container: true,
      header: true,
      headingLevel: level,
      child: Text(text, style: level == 1 ? theme.headlineSmall : theme.titleMedium),
    );
  }
}

/// How a state is drawn. The colour only supports the icon and the text.
enum Tone { good, neutral, attention, alert }

/// A visual cue paired with a label that also works without the icon.
class IconLabel extends StatelessWidget {
  const IconLabel(this.icon, this.label, {super.key});

  final IconData icon;
  final String label;

  @override
  Widget build(BuildContext context) => Row(
    mainAxisSize: MainAxisSize.min,
    children: [
      Icon(icon, size: 18),
      const SizedBox(width: 6),
      Flexible(child: Text(label)),
    ],
  );
}

class StatusChip extends StatelessWidget {
  const StatusChip({super.key, required this.label, required this.icon, required this.tone});

  final String label;
  final IconData icon;
  final Tone tone;

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    final (bg, fg) = switch (tone) {
      Tone.good => (cs.primaryContainer, cs.onPrimaryContainer),
      Tone.neutral => (cs.surfaceContainerHighest, cs.onSurface),
      Tone.attention => (cs.tertiaryContainer, cs.onTertiaryContainer),
      Tone.alert => (cs.errorContainer, cs.onErrorContainer),
    };
    return Container(
      padding: const EdgeInsets.symmetric(horizontal: 8, vertical: 2),
      decoration: BoxDecoration(
        color: bg,
        borderRadius: BorderRadius.circular(8),
        border: Border.all(color: fg),
      ),
      child: Row(
        mainAxisSize: MainAxisSize.min,
        children: [
          Icon(icon, size: 16, color: fg),
          const SizedBox(width: 4),
          Flexible(
            child: Text(
              label,
              style: TextStyle(color: fg, fontWeight: FontWeight.w600),
            ),
          ),
        ],
      ),
    );
  }
}

StatusChip presenceChip(String state) => switch (state) {
  'online' => const StatusChip(label: 'Online', icon: Icons.check_circle_outline, tone: Tone.good),
  'offline' => const StatusChip(label: 'Offline', icon: Icons.cloud_off, tone: Tone.alert),
  'no_heartbeats' => const StatusChip(
    label: 'No heartbeats',
    icon: Icons.hourglass_empty,
    tone: Tone.neutral,
  ),
  _ => StatusChip(label: state, icon: Icons.help_outline, tone: Tone.neutral),
};

StatusChip connectionChip(StateValue? v) => switch (v?.state) {
  null => const StatusChip(label: 'Not reported', icon: Icons.remove, tone: Tone.neutral),
  'Connected' => const StatusChip(label: 'Connected', icon: Icons.link, tone: Tone.good),
  'Disconnected' => const StatusChip(label: 'Disconnected', icon: Icons.link_off, tone: Tone.alert),
  final s => StatusChip(label: s, icon: Icons.help_outline, tone: Tone.neutral),
};

StatusChip powerChip(StateValue? v, {bool system = false}) => switch (v?.state) {
  null => StatusChip(
    label: system ? 'System power not reported' : 'Not reported',
    icon: Icons.remove,
    tone: Tone.neutral,
  ),
  'Started' => StatusChip(
    label: system ? 'System on' : 'On',
    icon: Icons.power_settings_new,
    tone: Tone.good,
  ),
  'Stopped' => StatusChip(
    label: system ? 'System off' : 'Off',
    icon: Icons.power_off_outlined,
    tone: Tone.neutral,
  ),
  final s => StatusChip(
    label: system ? 'System power: $s' : s,
    icon: Icons.help_outline,
    tone: Tone.neutral,
  ),
};

IconData kindIcon(String kind) => switch (kind) {
  AttentionKind.roomOffline => Icons.cloud_off,
  AttentionKind.deviceDisconnected => Icons.link_off,
  AttentionKind.deviceRepeatedChanges => Icons.swap_vert,
  AttentionKind.roomRepeatedlyOffline => Icons.repeat,
  _ => Icons.info_outline,
};

Tone kindTone(String kind) => switch (kind) {
  AttentionKind.roomOffline || AttentionKind.deviceDisconnected => Tone.alert,
  _ => Tone.attention,
};

/// A centred message for an empty or not-yet-loaded list.
class EmptyState extends StatelessWidget {
  const EmptyState({super.key, required this.icon, required this.text, this.action});

  final IconData icon;
  final String text;
  final Widget? action;

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    return Padding(
      padding: const EdgeInsets.all(24),
      child: Column(
        mainAxisSize: MainAxisSize.min,
        children: [
          Icon(icon, size: 40, color: cs.onSurfaceVariant),
          const SizedBox(height: 12),
          Text(
            text,
            textAlign: TextAlign.center,
            style: TextStyle(color: cs.onSurfaceVariant),
          ),
          if (action != null) ...[const SizedBox(height: 12), action!],
        ],
      ),
    );
  }
}

/// A search field with a visible label.
class SearchField extends StatelessWidget {
  const SearchField({super.key, required this.label, required this.onChanged, this.controller});

  final String label;
  final ValueChanged<String> onChanged;
  final TextEditingController? controller;

  @override
  Widget build(BuildContext context) => TextField(
    controller: controller,
    decoration: InputDecoration(labelText: label, prefixIcon: const Icon(Icons.search)),
    onChanged: onChanged,
  );
}

/// Shown while the first snapshot loads or when loading failed.
class LoadingOrError extends StatelessWidget {
  const LoadingOrError({super.key, required this.error, this.onRetry});

  final ApiException? error;
  final VoidCallback? onRetry;

  @override
  Widget build(BuildContext context) {
    final e = error;
    if (e == null) {
      return const Center(
        child: Padding(
          padding: EdgeInsets.all(24),
          child: Column(
            mainAxisSize: MainAxisSize.min,
            children: [
              CircularProgressIndicator(semanticsLabel: 'Loading live status'),
              SizedBox(height: 12),
              Text('Loading live status…'),
            ],
          ),
        ),
      );
    }
    return Center(
      child: Semantics(
        liveRegion: true,
        child: EmptyState(
          icon: Icons.cloud_off,
          text: e.statusCode == 503
              ? 'The server is starting or cannot reach its database. Trying again…'
              : '${e.message} Trying again…',
          action: onRetry == null
              ? null
              : OutlinedButton(onPressed: onRetry, child: const Text('Try now')),
        ),
      ),
    );
  }
}

/// Sets the browser tab title to "page · AV Monitoring Dashboard" (WCAG
/// 2.4.2). Desktop window titles are set by the platform runner.
class PageTitle extends StatelessWidget {
  const PageTitle({super.key, required this.page, required this.child});

  static const String app = 'AV Monitoring Dashboard';

  final String page;
  final Widget child;

  @override
  Widget build(BuildContext context) =>
      Title(title: '$page · $app', color: Theme.of(context).colorScheme.primary, child: child);
}
