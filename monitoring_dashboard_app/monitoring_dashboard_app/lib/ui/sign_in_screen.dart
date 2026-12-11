import 'package:avsm_client/avsm_client.dart';
import 'package:material_ui/material_ui.dart';
import 'package:provider/provider.dart';

import '../state/session_state.dart';
import '../state/settings_state.dart';
import 'theme/app_theme.dart';
import 'widgets/common.dart';

/// Downloads a server's certificate authority (desktop only). Replaced in
/// tests.
typedef CaDownloader = Future<CaCertificate> Function(Uri baseUrl);

class SignInScreen extends StatefulWidget {
  const SignInScreen({super.key, this.downloadCa = AvsmClient.downloadCa});

  final CaDownloader downloadCa;

  @override
  State<SignInScreen> createState() => _SignInScreenState();
}

class _SignInScreenState extends State<SignInScreen> {
  late final SettingsState _settings = context.read<SettingsState>();
  late final _address = TextEditingController(text: _settings.serverAddress ?? '');
  late final _username = TextEditingController(text: _settings.lastUsername ?? '');
  final _password = TextEditingController();
  final _token = TextEditingController();
  bool _useToken = false;
  bool _busy = false;
  String? _error;
  String? _addressError;

  @override
  void dispose() {
    _address.dispose();
    _username.dispose();
    _password.dispose();
    _token.dispose();
    super.dispose();
  }

  Uri? _parseAddress() {
    try {
      final uri = ServerAddress.parse(_address.text);
      setState(() => _addressError = null);
      return uri;
    } on FormatException catch (e) {
      setState(() => _addressError = e.message);
      return null;
    }
  }

  Future<void> _submit() async {
    final session = context.read<SessionState>();
    Uri? address;
    if (!session.addressIsFixed) {
      address = _parseAddress();
      if (address == null) return;
    }
    if (!_useToken && (_username.text.trim().isEmpty || _password.text.isEmpty)) {
      setState(() => _error = 'Enter your username and password.');
      return;
    }
    setState(() {
      _busy = true;
      _error = null;
    });
    final error = _useToken
        ? await session.signInWithToken(_token.text.trim(), address: address!)
        : await session.signIn(_username.text.trim(), _password.text, address: address);
    if (!mounted) return;
    setState(() {
      _busy = false;
      _error = error;
      if (error != null) _password.clear();
    });
  }

  Future<void> _trustCa() async {
    final address = _parseAddress();
    if (address == null) return;
    setState(() => _busy = true);
    try {
      final ca = await widget.downloadCa(address);
      if (!mounted) return;
      final trust = await showDialog<bool>(
        context: context,
        builder: (context) => AlertDialog(
          title: const Text('Trust this certificate authority?'),
          content: SingleChildScrollView(
            child: Column(
              mainAxisSize: MainAxisSize.min,
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                const Text(
                  'The server created its own certificate authority. Trust it only if '
                  'its SHA-256 fingerprint is the same as the one in the server log '
                  '(docker compose logs avsm-api | grep fingerprint).',
                ),
                const SizedBox(height: 12),
                SelectableText(
                  ca.sha256Fingerprint,
                  style: const TextStyle(fontFamily: 'monospace'),
                ),
              ],
            ),
          ),
          actions: [
            TextButton(onPressed: () => Navigator.pop(context, false), child: const Text('Cancel')),
            FilledButton(
              onPressed: () => Navigator.pop(context, true),
              child: const Text('They match: trust it'),
            ),
          ],
        ),
      );
      if (trust == true) _settings.trustedCa = ca;
    } on ApiException catch (e) {
      if (mounted) setState(() => _error = e.message);
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  @override
  Widget build(BuildContext context) {
    final session = context.watch<SessionState>();
    final settings = context.watch<SettingsState>();
    final cs = Theme.of(context).colorScheme;
    final desktop = !session.addressIsFixed;
    final typed = Uri.tryParse(_address.text.trim());
    final insecure = desktop && typed != null && typed.hasScheme && ServerAddress.isInsecure(typed);

    return PageTitle(
      page: 'Sign in',
      child: Scaffold(
        body: SafeArea(
          child: Center(
            child: SingleChildScrollView(
              padding: const EdgeInsets.all(24),
              child: ConstrainedBox(
                constraints: const BoxConstraints(maxWidth: 480),
                child: AutofillGroup(
                  child: Column(
                    crossAxisAlignment: CrossAxisAlignment.stretch,
                    children: [
                      const Heading('AV Monitoring Dashboard'),
                      const SizedBox(height: 4),
                      Text(
                        'Sign in to see the live status of rooms and devices.',
                        style: TextStyle(color: cs.onSurfaceVariant),
                      ),
                      if (session.notice != null) ...[
                        const SizedBox(height: 16),
                        Semantics(liveRegion: true, child: Text(session.notice!)),
                      ],
                      const SizedBox(height: 24),
                      if (desktop) ...[
                        TextField(
                          controller: _address,
                          keyboardType: TextInputType.url,
                          autocorrect: false,
                          decoration: InputDecoration(
                            labelText: 'Server address',
                            hintText: 'https://avsm.example.edu:8443',
                            errorText: _addressError,
                            errorMaxLines: fieldTextMaxLines,
                            helperText: insecure
                                ? 'This address is not encrypted: your password or token would '
                                      'cross the network readable. Use https:// unless the server '
                                      'is on this computer.'
                                : null,
                            helperMaxLines: fieldTextMaxLines,
                          ),
                          onChanged: (_) => setState(() => _addressError = null),
                        ),
                        const SizedBox(height: 8),
                        Wrap(
                          spacing: 8,
                          runSpacing: 4,
                          crossAxisAlignment: WrapCrossAlignment.center,
                          children: [
                            if (settings.trustedCa == null)
                              TextButton.icon(
                                onPressed: _busy ? null : _trustCa,
                                icon: const Icon(Icons.verified_user_outlined),
                                label: const Text('Trust the server\'s own certificate…'),
                              )
                            else ...[
                              Text(
                                'Trusted certificate authority ${settings.trustedCa!.sha256Fingerprint.substring(0, 11)}…',
                              ),
                              TextButton(
                                onPressed: () => settings.trustedCa = null,
                                child: const Text('Remove'),
                              ),
                            ],
                          ],
                        ),
                        const SizedBox(height: 16),
                        SegmentedButton<bool>(
                          segments: const [
                            ButtonSegment(value: false, label: Text('User account')),
                            ButtonSegment(value: true, label: Text('API token')),
                          ],
                          selected: {_useToken},
                          onSelectionChanged: (v) => setState(() {
                            _useToken = v.single;
                            _error = null;
                          }),
                        ),
                        const SizedBox(height: 16),
                      ],
                      if (_useToken)
                        TextField(
                          controller: _token,
                          obscureText: true,
                          autocorrect: false,
                          decoration: const InputDecoration(labelText: 'API token'),
                          onSubmitted: (_) => _submit(),
                        )
                      else ...[
                        TextField(
                          controller: _username,
                          autocorrect: false,
                          autofillHints: const [AutofillHints.username],
                          textInputAction: TextInputAction.next,
                          decoration: const InputDecoration(labelText: 'Username'),
                        ),
                        const SizedBox(height: 12),
                        TextField(
                          controller: _password,
                          obscureText: true,
                          autofillHints: const [AutofillHints.password],
                          decoration: const InputDecoration(labelText: 'Password'),
                          onSubmitted: (_) => _submit(),
                        ),
                      ],
                      const SizedBox(height: 16),
                      if (_error != null) ...[
                        Semantics(
                          liveRegion: true,
                          child: Text(_error!, style: TextStyle(color: cs.error)),
                        ),
                        const SizedBox(height: 12),
                      ],
                      FilledButton(
                        onPressed: _busy ? null : _submit,
                        child: Text(_busy ? 'Signing in…' : (_useToken ? 'Connect' : 'Sign in')),
                      ),
                    ],
                  ),
                ),
              ),
            ),
          ),
        ),
      ),
    );
  }
}
