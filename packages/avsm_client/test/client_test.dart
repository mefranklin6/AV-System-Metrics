import 'dart:async';
import 'dart:convert';

import 'package:avsm_client/avsm_client.dart';
import 'package:http/http.dart' as http;
import 'package:http/testing.dart';
import 'package:test/test.dart';

import 'fixtures.dart';

final base = Uri.parse('https://avsm.example.edu:8443');

http.Response json(Object body, {int status = 200, Map<String, String> headers = const {}}) =>
    http.Response(
      jsonEncode(body),
      status,
      headers: {'content-type': 'application/json', ...headers},
    );

void main() {
  test('sends the token and encodes room names as one path segment', () async {
    final seen = <http.BaseRequest>[];
    final client = AvsmClient(
      baseUrl: base,
      token: 'tok',
      handleCookies: false,
      httpClient: MockClient((r) async {
        seen.add(r);
        return json(roomResponse('a-1', 'B/1 2'));
      }),
    );
    final room = await client.statusClient('B/1 2');
    expect(room.position.sequence, 1);
    expect(
      seen.single.url.toString(),
      'https://avsm.example.edu:8443/api/v1/status/clients/B%2F1%202',
    );
    expect(seen.single.headers['Authorization'], 'Bearer tok');
    expect(seen.single.headers.containsKey('Cookie'), isFalse);
    expect((seen.single as http.Request).followRedirects, isFalse);
  });

  test('keeps the session cookie outside the browser', () async {
    final cookies = <String?>[];
    final client = AvsmClient(
      baseUrl: base,
      handleCookies: true,
      httpClient: MockClient((r) async {
        cookies.add(r.headers['Cookie']);
        switch (r.url.path) {
          case '/auth/login':
            expect(r.headers['Content-Type'], 'application/json');
            expect(jsonDecode(r.body), {'username': 'alice', 'password': 'pw'});
            return json(
              {'username': 'alice', 'expires_at': t2, 'idle_timeout_seconds': 3600},
              headers: {
                'set-cookie':
                    '$sessionCookieName=s3cr3t; Path=/; Secure; HttpOnly; SameSite=Strict',
              },
            );
          case '/auth/logout':
            return http.Response(
              '',
              204,
              headers: {
                'set-cookie':
                    '$sessionCookieName=; Path=/; Max-Age=0; Secure; HttpOnly; SameSite=Strict',
              },
            );
          default:
            return json(attentionResponse('a-1', []));
        }
      }),
    );
    final session = await client.login('alice', 'pw');
    expect(session.idleTimeout, const Duration(hours: 1));
    expect(cookies.single, isNull);
    await client.statusAttention();
    expect(cookies.last, '$sessionCookieName=s3cr3t');
    await client.logout();
    expect(client.sessionCookie, isNull);
  });

  group('in a browser, sign-in checks that the cookie was kept', () {
    AvsmClient browserClient({required bool kept, required List<String> paths}) => AvsmClient(
      baseUrl: base,
      handleCookies: false,
      httpClient: MockClient((r) async {
        paths.add(r.url.path);
        final session = {'username': 'alice', 'expires_at': t2, 'idle_timeout_seconds': 3600};
        if (r.url.path == '/auth/login' || kept) return json(session);
        return json({'code': 'unauthorized', 'detail': 'You are not signed in.'}, status: 401);
      }),
    );

    test('kept', () async {
      final paths = <String>[];
      final session = await browserClient(kept: true, paths: paths).login('alice', 'pw');
      expect(session.username, 'alice');
      expect(paths, ['/auth/login', '/auth/session']);
    });

    test('dropped', () async {
      final paths = <String>[];
      await expectLater(
        browserClient(kept: false, paths: paths).login('alice', 'pw'),
        throwsA(
          isA<ApiException>()
              .having((e) => e.kind, 'kind', ApiErrorKind.cookieRejected)
              .having((e) => e.needsSignIn, 'needsSignIn', isFalse)
              .having((e) => e.message, 'message', contains('https://')),
        ),
      );
      expect(paths, ['/auth/login', '/auth/session']);
    });
  });

  test('waits out short rate limits and reports long ones', () async {
    final waits = <Duration>[];
    var calls = 0;
    final client = AvsmClient(
      baseUrl: base,
      token: 'tok',
      sleep: (d) async => waits.add(d),
      httpClient: MockClient((r) async {
        calls++;
        if (calls == 1) {
          return json({'code': 'too_many_requests'}, status: 429, headers: {'retry-after': '1'});
        }
        if (calls == 2) return json(clientsResponse('a-1', []));
        return json({'code': 'too_many_requests'}, status: 429, headers: {'retry-after': '900'});
      }),
    );
    await client.statusClients();
    expect(waits, [const Duration(seconds: 1)]);
    await expectLater(
      client.statusClients(),
      throwsA(
        isA<ApiException>().having((e) => e.retryAfter, 'retryAfter', const Duration(seconds: 900)),
      ),
    );
  });

  test('getJson repeats list parameters and authenticates', () async {
    final seen = <http.BaseRequest>[];
    final client = AvsmClient(
      baseUrl: Uri.parse('https://av.example.edu/prefix'),
      token: 'tok',
      httpClient: MockClient((r) async {
        seen.add(r);
        return json({'events': []});
      }),
    );
    final j = await client.getJson(
      ['api', 'v1', 'events'],
      query: {
        'client': ['A 1', 'B&2'],
        'limit': 10,
      },
    );
    expect(j.raw['events'], isEmpty);
    final url = seen.single.url;
    expect(url.path, '/prefix/api/v1/events');
    expect(url.queryParametersAll['client'], ['A 1', 'B&2']);
    expect(url.queryParameters['limit'], '10');
    expect(seen.single.headers['Authorization'], 'Bearer tok');
  });

  test('getJson stops when cancelled, in flight or while waiting out a rate limit', () async {
    final hang = Completer<http.Response>();
    final inFlight = Completer<void>();
    final client = AvsmClient(
      baseUrl: base,
      token: 'tok',
      httpClient: MockClient((r) => hang.future),
    );
    final request = client.getJson(['api', 'v1', 'info'], cancelled: inFlight.future);
    inFlight.complete();
    await expectLater(
      request,
      throwsA(isA<ApiException>().having((e) => e.kind, 'kind', ApiErrorKind.cancelled)),
    );

    final waiting = Completer<void>();
    final sleeping = Completer<void>();
    var calls = 0;
    final limited = AvsmClient(
      baseUrl: base,
      token: 'tok',
      sleep: (d) {
        waiting.complete();
        return sleeping.future;
      },
      httpClient: MockClient((r) async {
        calls++;
        return json({'code': 'too_many_requests'}, status: 429, headers: {'retry-after': '30'});
      }),
    );
    final cancel = Completer<void>();
    final retried = limited.getJson(['api', 'v1', 'info'], cancelled: cancel.future);
    await waiting.future;
    cancel.complete();
    await expectLater(
      retried,
      throwsA(isA<ApiException>().having((e) => e.kind, 'kind', ApiErrorKind.cancelled)),
    );
    expect(calls, 1);
  });

  test('reports redirects, problem documents, and network failures', () async {
    Future<ApiException> failure(http.Response Function() respond) async {
      final client = AvsmClient(baseUrl: base, httpClient: MockClient((r) async => respond()));
      try {
        await client.statusClients();
      } on ApiException catch (e) {
        return e;
      }
      fail('no exception');
    }

    expect(
      (await failure(() => http.Response('', 302, headers: {'location': 'http://x'}))).kind,
      ApiErrorKind.redirect,
    );
    expect((await failure(() => json({'code': 'forbidden'}, status: 403))).needsSignIn, isTrue);
    expect((await failure(() => throw http.ClientException('refused'))).kind, ApiErrorKind.network);
    expect((await failure(() => http.Response('<html>', 200))).kind, ApiErrorKind.invalidResponse);
  });

  test('health is false when the database is unreachable', () async {
    final client = AvsmClient(
      baseUrl: base,
      httpClient: MockClient((r) async => json({'ok': false}, status: 503)),
    );
    expect(await client.health(), isFalse);
  });

  test('opens the stream from a position and decodes it', () async {
    final body = StreamController<List<int>>();
    late http.BaseRequest seen;
    final client = AvsmClient(
      baseUrl: base,
      token: 'tok',
      httpClient: MockClient.streaming((r, _) async {
        seen = r;
        return http.StreamedResponse(
          body.stream,
          200,
          headers: {'content-type': 'text/event-stream; charset=utf-8'},
        );
      }),
    );
    final connection = await client.openStream(lastEventId: 'abc-7', clients: ['SCI-101']);
    expect(seen.url.queryParametersAll, {
      'client': ['SCI-101'],
      'last_event_id': ['abc-7'],
    });
    expect(seen.headers['Accept'], 'text/event-stream');
    final frames = connection.frames.toList();
    body.add(utf8.encode('retry: 5000\n\nid: abc-8\nevent: event\ndata: {}\n\n'));
    await body.close();
    expect((await frames).whereType<SseEvent>().single.id, 'abc-8');
  });

  test('a refused stream reports why', () async {
    final client = AvsmClient(
      baseUrl: base,
      httpClient: MockClient.streaming(
        (r, _) async => http.StreamedResponse(
          Stream.value(utf8.encode('{"code":"too_many_requests"}')),
          429,
          headers: {'retry-after': '5', 'content-type': 'application/problem+json'},
        ),
      ),
    );
    await expectLater(
      client.openStream(),
      throwsA(
        isA<ApiException>()
            .having((e) => e.kind, 'kind', ApiErrorKind.tooManyRequests)
            .having((e) => e.retryAfter, 'retryAfter', const Duration(seconds: 5)),
      ),
    );
  });
}
