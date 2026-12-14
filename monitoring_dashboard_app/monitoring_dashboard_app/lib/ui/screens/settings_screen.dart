import 'package:avsm_client/avsm_client.dart';
import 'package:material_ui/material_ui.dart';
import 'package:provider/provider.dart';

import '../../state/session_state.dart';
import '../../state/settings_state.dart';
import '../../status/format.dart';
import '../clock.dart';
import '../theme/app_theme.dart';
import '../widgets/common.dart';

const String appVersion = '1.0.0';

class SettingsScreen extends StatelessWidget {
  const SettingsScreen({super.key});

  @override
  Widget build(BuildContext context) {
    final s = context.watch<SettingsState>();
    final session = context.watch<SessionState>();
    return ListView(
      padding: const EdgeInsets.all(16),
      children: [
        const Heading('Settings'),
        const SizedBox(height: 16),
        _Section(
          title: 'Display',
          children: [
            const Text('Theme'),
            const SizedBox(height: 8),
            SegmentedButton<ThemeMode>(
              segments: const [
                ButtonSegment(value: ThemeMode.system, label: Text('System')),
                ButtonSegment(value: ThemeMode.light, label: Text('Light')),
                ButtonSegment(value: ThemeMode.dark, label: Text('Dark')),
              ],
              selected: {s.themeMode},
              onSelectionChanged: (v) => s.themeMode = v.single,
            ),
            SwitchListTile(
              title: const Text('High contrast'),
              value: s.highContrast,
              onChanged: (v) => s.highContrast = v,
            ),
            SwitchListTile(
              title: const Text('Reduce motion'),
              subtitle: const Text('Turns off animations. The system setting also does.'),
              value: s.reduceMotion,
              onChanged: (v) => s.reduceMotion = v,
            ),
            SwitchListTile(
              title: const Text('24-hour clock'),
              value: s.use24Hour,
              onChanged: (v) => s.use24Hour = v,
            ),
            ExcludeSemantics(child: Text('Text size: ${(s.textScale * 100).round()}%')),
            // One node named "Text size" with a value such as "150 percent".
            MergeSemantics(
              child: Semantics(
                label: 'Text size',
                child: Slider(
                  value: s.textScale,
                  min: SettingsState.minTextScale,
                  max: SettingsState.maxTextScale,
                  divisions: 8,
                  semanticFormatterCallback: (v) => '${(v * 100).round()} percent',
                  onChanged: (v) => s.textScale = v,
                ),
              ),
            ),
          ],
        ),
        _Section(
          title: 'Screen reader',
          children: [
            SwitchListTile(
              title: const Text('Announce changes'),
              subtitle: const Text(
                'A short summary, such as "1 room went offline", at most every '
                '10 seconds. Nothing is announced while updates are paused.',
              ),
              value: s.announceChanges,
              onChanged: (v) => s.announceChanges = v,
            ),
          ],
        ),
        _Section(
          title: 'Account',
          children: [
            Text(
              session.usesToken
                  ? 'Connected with an API token.'
                  : 'Signed in as ${session.session?.username ?? ''}.',
            ),
            if (session.client != null) Text('Server: ${session.client!.baseUrl}'),
            const SizedBox(height: 12),
            if (!session.usesToken) const _ChangePasswordForm(),
            const SizedBox(height: 12),
            OutlinedButton.icon(
              onPressed: session.signOut,
              icon: const Icon(Icons.logout),
              label: Text(session.usesToken ? 'Disconnect' : 'Sign out'),
            ),
          ],
        ),
        const _ServerSection(),
        _Section(
          title: 'About',
          children: [
            const Text('AV Monitoring Dashboard $appVersion'),
            const Text('Live status of AV rooms and devices from AV System Metrics.'),
            const SizedBox(height: 8),
            OutlinedButton(
              onPressed: () => showLicensePage(
                context: context,
                applicationName: 'AV Monitoring Dashboard',
                applicationVersion: appVersion,
              ),
              child: const Text('Open-source licences'),
            ),
          ],
        ),
      ],
    );
  }
}

class _Section extends StatelessWidget {
  const _Section({required this.title, required this.children});

  final String title;
  final List<Widget> children;

  @override
  Widget build(BuildContext context) => Padding(
    padding: const EdgeInsets.only(bottom: 16),
    child: Card(
      semanticContainer: false,
      child: Padding(
        padding: const EdgeInsets.all(16),
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [Heading(title, level: 2), const SizedBox(height: 8), ...children],
        ),
      ),
    ),
  );
}

/// Server facts from `/api/v1/info`, loaded when the screen opens.
class _ServerSection extends StatefulWidget {
  const _ServerSection();

  @override
  State<_ServerSection> createState() => _ServerSectionState();
}

class _ServerSectionState extends State<_ServerSection> {
  Future<ServerInfo>? _info;

  @override
  void initState() {
    super.initState();
    _load();
  }

  void _load() {
    final client = context.read<SessionState>().client;
    // A block body: an arrow would return the Future, which setState rejects.
    final info = client?.info();
    setState(() {
      _info = info;
    });
  }

  @override
  Widget build(BuildContext context) {
    final t = TimeText(
      context.watch<NowClock>().now,
      use24Hour: context.select<SettingsState, bool>((s) => s.use24Hour),
    );
    return _Section(
      title: 'Server',
      children: [
        FutureBuilder<ServerInfo>(
          future: _info,
          builder: (context, snap) {
            if (snap.hasError) {
              final e = snap.error;
              return Text(e is ApiException ? e.message : 'Could not load the server information.');
            }
            final info = snap.data;
            if (info == null) return const Text('Loading…');
            final tls = switch (info.tlsMode) {
              'off' => 'TLS: handled by a proxy in front of the server',
              final mode =>
                'TLS: $mode'
                    '${info.tlsExpiresAt == null ? '' : ', certificate valid until ${t.clock(info.tlsExpiresAt!)}'}',
            };
            final purge = switch (info.purgeStatus) {
              null => 'Heartbeat cleanup: has not run yet',
              final status =>
                'Heartbeat cleanup: $status'
                    '${info.purgeFinishedAt == null ? '' : ' at ${t.clock(info.purgeFinishedAt!)}'}',
            };
            return Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                Text(
                  'Live status: ${info.monitor.state} ${t.since(info.monitor.since)}, '
                  '${plural(info.monitor.rooms, 'room')}',
                ),
                Text(
                  info.lastEvent == null
                      ? 'No events stored yet'
                      : 'Latest stored event: ${t.clockAgo(info.lastEvent!)}',
                ),
                Text(purge),
                Text(tls),
              ],
            );
          },
        ),
        const SizedBox(height: 8),
        TextButton(onPressed: _load, child: const Text('Refresh server information')),
      ],
    );
  }
}

class _ChangePasswordForm extends StatefulWidget {
  const _ChangePasswordForm();

  @override
  State<_ChangePasswordForm> createState() => _ChangePasswordFormState();
}

class _ChangePasswordFormState extends State<_ChangePasswordForm> {
  final _current = TextEditingController();
  final _next = TextEditingController();
  final _repeat = TextEditingController();
  String? _message;
  bool _ok = false;
  bool _busy = false;

  @override
  void dispose() {
    _current.dispose();
    _next.dispose();
    _repeat.dispose();
    super.dispose();
  }

  Future<void> _submit() async {
    String? problem;
    if (_next.text.length < 12) {
      problem = 'The new password needs at least 12 characters.';
    } else if (_next.text.length > 256) {
      problem = 'The new password can have at most 256 characters.';
    } else if (_next.text != _repeat.text) {
      problem = 'The two new passwords are not the same.';
    }
    if (problem != null) {
      setState(() {
        _message = problem;
        _ok = false;
      });
      return;
    }
    setState(() => _busy = true);
    final error = await context.read<SessionState>().changePassword(_current.text, _next.text);
    if (!mounted) return;
    setState(() {
      _busy = false;
      _ok = error == null;
      _message = error ?? 'Password changed. Your other sessions have ended.';
      if (_ok) {
        _current.clear();
        _next.clear();
        _repeat.clear();
      }
    });
  }

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    return AutofillGroup(
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          const Text('Change your password'),
          const SizedBox(height: 8),
          TextField(
            controller: _current,
            obscureText: true,
            autofillHints: const [AutofillHints.password],
            decoration: const InputDecoration(labelText: 'Current password'),
          ),
          const SizedBox(height: 8),
          TextField(
            controller: _next,
            obscureText: true,
            autofillHints: const [AutofillHints.newPassword],
            decoration: const InputDecoration(
              labelText: 'New password',
              helperText: '12 to 256 characters',
              helperMaxLines: fieldTextMaxLines,
            ),
          ),
          const SizedBox(height: 8),
          TextField(
            controller: _repeat,
            obscureText: true,
            autofillHints: const [AutofillHints.newPassword],
            decoration: const InputDecoration(labelText: 'New password again'),
            onSubmitted: (_) => _submit(),
          ),
          const SizedBox(height: 8),
          if (_message != null)
            Semantics(
              liveRegion: true,
              child: Text(_message!, style: TextStyle(color: _ok ? cs.onSurface : cs.error)),
            ),
          const SizedBox(height: 8),
          FilledButton(onPressed: _busy ? null : _submit, child: const Text('Change password')),
        ],
      ),
    );
  }
}
