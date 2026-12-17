import 'dart:convert';

import 'package:http/http.dart' as http;
import 'package:http/testing.dart';

/// The password the fake server accepts for every username.
const fakePassword = 'correct horse battery staple';

/// The session cookie value the fake server hands out.
const fakeSessionId = 'session-0123456789abcdef';

/// A fake API server with sign-in: `/auth/login` sets the session cookie
/// for [fakePassword], `/auth/logout` ends it, and the history endpoints
/// answer only with that cookie (401 otherwise, as an expired session
/// does). [expired] makes every data request answer 401. [requests]
/// collects each request.
MockClient fakeSessionServer({List<http.Request>? requests, bool Function()? expired}) {
  var signedIn = false;
  http.Response json(Object body, [int status = 200, Map<String, String> headers = const {}]) =>
      http.Response(jsonEncode(body), status, headers: {'content-type': 'application/json', ...headers});
  http.Response problem(int status, String code) =>
      json({'type': 'about:blank', 'status': status, 'code': code, 'detail': code}, status);

  return MockClient((req) async {
    requests?.add(req);
    final path = req.url.path;
    final hasCookie = (req.headers['Cookie'] ?? '').contains('__Host-avsm_session=$fakeSessionId');
    final session = {
      'username': 'tester',
      'expires_at': '2026-12-12T00:00:00Z',
      'idle_timeout_seconds': 1800,
    };
    switch (path) {
      case '/auth/login':
        final body = jsonDecode(req.body) as Map;
        if (body['password'] != fakePassword) return problem(401, 'invalid_credentials');
        signedIn = true;
        return json({...session, 'username': body['username']}, 200, {
          'set-cookie': '__Host-avsm_session=$fakeSessionId; Path=/; Secure; HttpOnly; SameSite=Strict',
        });
      case '/auth/logout':
        signedIn = false;
        return http.Response('', 204, headers: {'set-cookie': '__Host-avsm_session=; Path=/; Max-Age=0'});
      case '/auth/session':
        return signedIn && hasCookie ? json(session) : problem(401, 'unauthorized');
    }
    if (!signedIn || !hasCookie || (expired?.call() ?? false)) return problem(401, 'unauthorized');
    return switch (req.url.pathSegments.last) {
      'info' => json({
          'api_version': '1',
          'server_time': '2026-11-11T00:00:00.000000Z',
          'activity_range': {'first_event': '2026-09-01T00:00:00.000000Z', 'last_event': '2026-11-10T00:00:00.000000Z'},
          'heartbeat_purge': {'enabled_status': 'succeeded', 'retention_days': 30, 'cutoff': null, 'finished_at': null},
        }),
      'clients' => json({
          'clients': [
            {'clientname': 'BSS_245', 'event_count': 1, 'heartbeat_count': 0, 'first_event': null, 'last_event': null, 'last_heartbeat': null},
          ]
        }),
      'events' => json({
          'events': [
            {
              'id': 1,
              'clientname': 'BSS_245',
              'event_timestamp': '2026-11-10T10:00:00.000001Z',
              'metric': 'Projector 1',
              'action': 'Started',
              'event_id': '00000000-0000-4000-8000-000000000001',
              'received_at': '2026-11-10T10:00:05.000000Z',
            }
          ],
          'next_cursor': null,
        }),
      'records' => json({'records': [], 'next_cursor': null}),
      'runs' => json({'truncated': false, 'runs': []}),
      _ => json({'truncated': false, 'series': []}),
    };
  });
}
