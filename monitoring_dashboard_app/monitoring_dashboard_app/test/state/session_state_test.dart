import 'dart:convert';

import 'package:avsm_client/avsm_client.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:http/http.dart' as http;
import 'package:http/testing.dart';
import 'package:monitoring_dashboard_app/state/session_state.dart';
import 'package:monitoring_dashboard_app/state/settings_state.dart';
import 'package:shared_preferences/shared_preferences.dart';

import '../helpers.dart';

http.Response json(Object body, int status) =>
    http.Response(jsonEncode(body), status, headers: {'content-type': 'application/json'});

final sessionJson = {'username': 'alice', 'expires_at': iso(now), 'idle_timeout_seconds': 3600};

Future<SessionState> sessionWith(
  Future<http.Response> Function(http.Request) handler, {
  Uri? servedFrom,
}) async {
  SharedPreferences.setMockInitialValues({});
  final settings = await SettingsState.load();
  return SessionState(
    settings: settings,
    servedFrom: servedFrom,
    clientFactory: (base, {token, trustedCa}) => AvsmClient(
      baseUrl: base,
      token: token,
      httpClient: MockClient(handler),
      handleCookies: true,
    ),
  );
}

void main() {
  final server = Uri.parse('https://avsm.example.edu:8443');

  test('the web app finds an existing session', () async {
    final s = await sessionWith((r) async => json(sessionJson, 200), servedFrom: server);
    await s.restore();
    expect(s.stage, SessionStage.signedIn);
    expect(s.session!.username, 'alice');

    final none = await sessionWith(
      (r) async => json({'code': 'unauthorized'}, 401),
      servedFrom: server,
    );
    await none.restore();
    expect(none.stage, SessionStage.signedOut);
  });

  test('desktop sign-in remembers the server and username', () async {
    final s = await sessionWith(
      (r) async => r.url.path == '/auth/login'
          ? json(sessionJson, 200)
          : json({'code': 'invalid_credentials'}, 401),
    );
    await s.restore();
    expect(s.stage, SessionStage.signedOut);
    expect(await s.signIn('alice', 'pw', address: server), isNull);
    expect(s.stage, SessionStage.signedIn);
    expect(s.settings.serverAddress, server.toString());
    expect(s.settings.lastUsername, 'alice');
    s.sessionEnded();
    expect(s.stage, SessionStage.signedOut);
    expect(s.notice, contains('session has ended'));
  });

  test('sign-in failures are explained', () async {
    final s = await sessionWith((r) async => json({'code': 'invalid_credentials'}, 401));
    expect(
      await s.signIn('alice', 'nope', address: server),
      'The username or password is not correct.',
    );
    final locked = await sessionWith(
      (r) async => http.Response(
        jsonEncode({'code': 'too_many_requests'}),
        429,
        headers: {'retry-after': '900', 'content-type': 'application/problem+json'},
      ),
    );
    expect(await locked.signIn('alice', 'pw', address: server), contains('15 minutes'));
  });

  test('an API token is checked before use', () async {
    final s = await sessionWith(
      (r) async => r.headers['Authorization'] == 'Bearer avsm_${'a' * 43}'
          ? json({
              'server_time': iso(now),
              'monitor': monitorJson(),
              'stream_position': 'a-1',
              'attention': <Object?>[],
            }, 200)
          : json({'code': 'forbidden'}, 403),
    );
    expect(await s.signInWithToken('short', address: server), contains('too short'));
    expect(await s.signInWithToken('avsm_${'b' * 43}', address: server), contains('refused'));
    expect(await s.signInWithToken('avsm_${'a' * 43}', address: server), isNull);
    expect(s.usesToken, isTrue);
    s.sessionEnded();
    expect(s.notice, contains('token'));
  });

  test('password changes report a wrong current password', () async {
    final s = await sessionWith(
      (r) async => switch (r.url.path) {
        '/auth/login' => json(sessionJson, 200),
        _ => json({'code': 'invalid_credentials'}, 403),
      },
    );
    await s.signIn('alice', 'pw', address: server);
    expect(
      await s.changePassword('wrong', 'a new password!'),
      'The current password is not correct.',
    );
  });
}
