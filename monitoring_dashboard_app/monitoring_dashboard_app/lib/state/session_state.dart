import 'package:avsm_client/avsm_client.dart';
import 'package:flutter/foundation.dart';

import 'settings_state.dart';

enum SessionStage { checking, signedOut, signedIn }

typedef ClientFactory = AvsmClient Function(Uri baseUrl, {String? token, CaCertificate? trustedCa});

AvsmClient _defaultClient(Uri baseUrl, {String? token, CaCertificate? trustedCa}) =>
    AvsmClient(baseUrl: baseUrl, token: token, trustedCa: trustedCa);

/// Who is signed in, and the client their requests go through.
///
/// In a browser the app is served by the API server, so it talks to its
/// own origin and the browser keeps the session cookie. On desktop the
/// person enters the server address, and may use an API token instead.
class SessionState extends ChangeNotifier {
  SessionState({required this.settings, ClientFactory? clientFactory, Uri? servedFrom})
    : _clientFactory = clientFactory ?? _defaultClient,
      servedFrom =
          servedFrom ?? (kIsWeb ? Uri.base.replace(path: '/', query: null, fragment: null) : null);

  final SettingsState settings;
  final ClientFactory _clientFactory;

  /// The server the web app was loaded from; null on desktop.
  final Uri? servedFrom;

  bool get addressIsFixed => servedFrom != null;

  SessionStage get stage => _stage;
  SessionStage _stage = SessionStage.checking;

  AvsmClient? get client => _client;
  AvsmClient? _client;

  /// The signed-in user; null when using an API token.
  Session? get session => _session;
  Session? _session;

  bool get usesToken => _client?.token != null;

  /// Why the person was signed out, shown on the sign-in screen.
  String? get notice => _notice;
  String? _notice;

  /// Increases at every sign-in, so per-session state is rebuilt.
  int get generation => _generation;
  int _generation = 0;

  /// Checks for an existing session (web) and settles on a stage.
  Future<void> restore() async {
    final origin = servedFrom;
    if (origin == null) {
      _stage = SessionStage.signedOut;
      notifyListeners();
      return;
    }
    final client = _clientFactory(origin);
    try {
      final s = await client.session();
      if (s != null) {
        _signedIn(client, s);
        return;
      }
    } on ApiException {
      // Shown when the person signs in.
    }
    client.close();
    _stage = SessionStage.signedOut;
    notifyListeners();
  }

  /// Signs in with a username and password. Returns a message for people
  /// when it fails.
  Future<String?> signIn(String username, String password, {Uri? address}) async {
    final base = servedFrom ?? address;
    if (base == null) return 'Enter the server address.';
    final client = _clientFactory(base, trustedCa: settings.trustedCa);
    try {
      final s = await client.login(username, password);
      settings.lastUsername = username;
      if (servedFrom == null) settings.serverAddress = base.toString();
      _signedIn(client, s);
      return null;
    } on ApiException catch (e) {
      client.close();
      return signInMessage(e);
    }
  }

  /// Desktop: uses an API token instead of a user account.
  Future<String?> signInWithToken(String token, {required Uri address}) async {
    final problem = ServerAddress.tokenProblem(token);
    if (problem != null) return problem;
    final client = _clientFactory(address, token: token, trustedCa: settings.trustedCa);
    try {
      await client.statusAttention();
      settings.serverAddress = address.toString();
      _signedIn(client, null);
      return null;
    } on ApiException catch (e) {
      client.close();
      if (e.kind == ApiErrorKind.unavailable && e.statusCode == 503) {
        // Live status is still starting; the token works.
        settings.serverAddress = address.toString();
        _signedIn(_clientFactory(address, token: token, trustedCa: settings.trustedCa), null);
        return null;
      }
      return signInMessage(e);
    }
  }

  Future<void> signOut() async {
    final client = _client;
    if (client != null && client.token == null) {
      try {
        await client.logout();
      } on ApiException {
        // Signed out locally either way.
      }
    }
    _end(null);
  }

  /// The server ended the session (expired, signed out elsewhere, user
  /// disabled, or token revoked).
  void sessionEnded() => _end(
    usesToken
        ? 'The server no longer accepts this API token. Enter a current token.'
        : 'Your session has ended. Sign in again.',
  );

  /// After a password change the current session stays signed in.
  Future<String?> changePassword(String current, String next) async {
    final client = _client;
    if (client == null) return 'You are signed out.';
    try {
      await client.changePassword(current, next);
      return null;
    } on ApiException catch (e) {
      return switch (e.kind) {
        ApiErrorKind.invalidCredentials => 'The current password is not correct.',
        ApiErrorKind.badRequest => e.detail ?? 'The new password does not meet the rules.',
        _ => e.message,
      };
    }
  }

  void _signedIn(AvsmClient client, Session? s) {
    _client?.close();
    _client = client;
    _session = s;
    _notice = null;
    _generation++;
    _stage = SessionStage.signedIn;
    notifyListeners();
  }

  void _end(String? notice) {
    _client?.close();
    _client = null;
    _session = null;
    _notice = notice;
    _stage = SessionStage.signedOut;
    notifyListeners();
  }

  @override
  void dispose() {
    _client?.close();
    super.dispose();
  }

  static String signInMessage(ApiException e) {
    switch (e.kind) {
      case ApiErrorKind.invalidCredentials:
        return 'The username or password is not correct.';
      case ApiErrorKind.tooManyRequests:
        return e.message;
      case ApiErrorKind.forbidden:
        return 'The server refused the sign-in. Your network may not be allowed '
            'to use the dashboard, or the token is not valid.';
      case ApiErrorKind.unauthorized:
        return 'The server did not accept the token.';
      case ApiErrorKind.network:
        return kIsWeb
            ? 'Could not reach the server.'
            : 'Could not reach the server. Check the address and your network. '
                  'If the server uses a certificate from its own certificate '
                  'authority, trust that certificate first.';
      default:
        return e.detail ?? e.message;
    }
  }
}
