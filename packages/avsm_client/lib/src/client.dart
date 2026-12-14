// Client for the AV System Metrics API server (Self_Hosted/api). See that
// folder's README.md and openapi.yaml for the contract.
//
// * Tokens and session cookies are only sent in headers, never in URLs or
//   exception messages.
// * Redirects are not followed, so credentials never reach another host.

import 'dart:async';
import 'dart:convert';

import 'package:http/http.dart' as http;

import 'ca_certificate.dart';
import 'errors.dart';
import 'live_status.dart';
import 'models.dart';
import 'platform_stub.dart' if (dart.library.io) 'platform_io.dart' as platform;
import 'sse.dart';

/// The name of the server's session cookie.
const String sessionCookieName = '__Host-avsm_session';

class AvsmClient implements LiveStatusSource {
  /// [baseUrl] is the server root, such as `https://avsm.example.edu:8443`
  /// (see [ServerAddress.parse]). Apps served by the server use their own
  /// origin and sign in; other apps pass an API [token].
  ///
  /// Without [httpClient], the client trusts the system's certificate
  /// authorities plus [trustedCa] (desktop and mobile only).
  AvsmClient({
    required this.baseUrl,
    this.token,
    http.Client? httpClient,
    CaCertificate? trustedCa,
    this.timeout = const Duration(seconds: 30),
    Future<void> Function(Duration delay)? sleep,
    bool? handleCookies,
  }) : _http = httpClient ?? platform.createPlatformClient(trustedCa: trustedCa),
       _ownsClient = httpClient == null,
       _handleCookies = handleCookies ?? !platform.platformHandlesCookies,
       _sleep = sleep ?? Future<void>.delayed;

  final Uri baseUrl;

  /// An API token, sent as `Authorization: Bearer`. Null for sign-in.
  String? token;

  /// Outside a browser, the session cookie from [login]. Apps may store
  /// it securely and set it again on the next start.
  String? sessionCookie;

  /// Per-request timeout (for the stream: until its headers arrive).
  final Duration timeout;

  final http.Client _http;
  final bool _ownsClient;
  final bool _handleCookies;
  final Future<void> Function(Duration delay) _sleep;

  /// A `429` with a `Retry-After` of at most this long is waited out and
  /// retried, up to [maxRateLimitRetries] times. Longer waits are lockouts.
  static const Duration maxAutomaticRetryAfter = Duration(seconds: 60);
  static const int maxRateLimitRetries = 3;

  /// Downloads the server's generated certificate authority (desktop and
  /// mobile only). Show its fingerprint to the person before trusting it.
  static Future<CaCertificate> downloadCa(Uri baseUrl) => platform.downloadServerCa(baseUrl);

  void close() {
    if (_ownsClient) _http.close();
  }

  // ------------------------------------------------------------ endpoints

  /// `GET /health`: true when the server can reach its database.
  Future<bool> health() async {
    try {
      final j = await _json('GET', ['health'], authenticated: false);
      return j.raw['ok'] == true;
    } on ApiException catch (e) {
      if (e.statusCode == 503) return false;
      rethrow;
    }
  }

  Future<ServerInfo> info() async => ServerInfo.fromJson(await _json('GET', ['api', 'v1', 'info']));

  @override
  Future<StatusClients> statusClients() async =>
      StatusClients.fromJson(await _json('GET', ['api', 'v1', 'status', 'clients']));

  @override
  Future<StatusClient> statusClient(String clientName) async =>
      StatusClient.fromJson(await _json('GET', ['api', 'v1', 'status', 'clients', clientName]));

  @override
  Future<StatusAttention> statusAttention() async =>
      StatusAttention.fromJson(await _json('GET', ['api', 'v1', 'status', 'attention']));

  /// Signs in. On success the server sets the session cookie (kept by the
  /// browser, or by this client elsewhere).
  ///
  /// In a browser the cookie is out of the app's reach, so the session is
  /// checked once: a browser that drops the cookie (a plain-HTTP page, or a
  /// proxy that rewrites it) fails here with [ApiErrorKind.cookieRejected]
  /// instead of on the next request.
  Future<Session> login(String username, String password) async {
    final j = await _json(
      'POST',
      ['auth', 'login'],
      body: {'username': username, 'password': password},
      authenticated: false,
    );
    final signedIn = Session.fromJson(j);
    if (!_handleCookies && await session() == null) {
      throw ApiException(
        ApiErrorKind.cookieRejected,
        ApiException.describe(ApiErrorKind.cookieRejected, null),
      );
    }
    return signedIn;
  }

  /// The signed-in user, or null when there is no valid session.
  Future<Session?> session() async {
    try {
      return Session.fromJson(await _json('GET', ['auth', 'session']));
    } on ApiException catch (e) {
      if (e.kind == ApiErrorKind.unauthorized) return null;
      rethrow;
    }
  }

  Future<void> logout() async {
    try {
      await _json('POST', ['auth', 'logout'], body: const <String, Object?>{});
    } finally {
      sessionCookie = null;
    }
  }

  /// Changes the signed-in user's password. A wrong [current] password is
  /// [ApiErrorKind.invalidCredentials].
  Future<void> changePassword(String current, String next) async {
    await _json(
      'POST',
      ['auth', 'password'],
      body: {'current_password': current, 'new_password': next},
    );
  }

  /// Opens `GET /api/v1/stream`, continuing after [lastEventId] when
  /// given. Close the connection to stop it.
  @override
  Future<LiveStreamConnection> openStream({
    String? lastEventId,
    List<String> clients = const [],
  }) async {
    final abort = Completer<void>();
    void stop() {
      if (!abort.isCompleted) abort.complete();
    }

    final request =
        http.AbortableRequest(
            'GET',
            _uri(
              ['api', 'v1', 'stream'],
              {
                if (clients.isNotEmpty) 'client': clients,
                if (lastEventId != null && lastEventId.isNotEmpty) 'last_event_id': lastEventId,
              },
            ),
            abortTrigger: abort.future,
          )
          ..followRedirects = false
          ..headers['Accept'] = 'text/event-stream';
    _authenticate(request);

    final http.StreamedResponse response;
    try {
      response = await _http.send(request).timeout(timeout);
    } on TimeoutException {
      stop();
      throw ApiException(ApiErrorKind.timeout, ApiException.describe(ApiErrorKind.timeout, null));
    } catch (e) {
      stop();
      throw _transportError(e);
    }
    if (response.statusCode != 200) {
      List<int> body;
      try {
        body = await response.stream.toBytes().timeout(timeout);
      } catch (_) {
        body = const [];
      }
      stop();
      throw _statusError(response.statusCode, response.headers, body);
    }
    final type = response.headers['content-type'] ?? '';
    if (!type.startsWith('text/event-stream')) {
      stop();
      throw ApiException.invalid('the stream is not text/event-stream');
    }
    return LiveStreamConnection(response.stream.transform(const SseDecoder()), stop);
  }

  /// GETs a JSON object from any endpoint below [baseUrl], such as
  /// `['api', 'v1', 'events']`, with the same authentication, error
  /// handling and rate-limit retries as the typed methods. A [List] value in
  /// [query] repeats the parameter. When [cancelled] completes, the request
  /// in flight, or a rate-limit wait, ends with [ApiErrorKind.cancelled].
  Future<JsonReader> getJson(
    List<String> path, {
    Map<String, Object> query = const {},
    Future<void>? cancelled,
    bool authenticated = true,
  }) => _json('GET', path, query: query, cancelled: cancelled, authenticated: authenticated);

  // ------------------------------------------------------------ plumbing

  static const ApiException _cancelledError = ApiException(
    ApiErrorKind.cancelled,
    'The request was cancelled.',
  );

  Uri _uri(List<String> path, [Map<String, Object> query = const {}]) {
    final params = <String, Object>{};
    query.forEach((k, v) => params[k] = v is List ? v.map((e) => '$e').toList() : '$v');
    return baseUrl.replace(
      pathSegments: [...baseUrl.pathSegments.where((s) => s.isNotEmpty), ...path],
      queryParameters: params.isEmpty ? null : params,
    );
  }

  void _authenticate(http.BaseRequest request) {
    final t = token;
    if (t != null && t.isNotEmpty) {
      request.headers['Authorization'] = 'Bearer $t';
    }
    final cookie = sessionCookie;
    if (_handleCookies && cookie != null && cookie.isNotEmpty) {
      request.headers['Cookie'] = '$sessionCookieName=$cookie';
    }
  }

  Future<JsonReader> _json(
    String method,
    List<String> path, {
    Map<String, Object> query = const {},
    Object? body,
    bool authenticated = true,
    Future<void>? cancelled,
  }) async {
    var isCancelled = false;
    cancelled?.then((_) => isCancelled = true, onError: (_) => isCancelled = true).ignore();
    for (var attempt = 0; ; attempt++) {
      if (isCancelled) throw _cancelledError;
      try {
        return await _jsonOnce(
          method,
          path,
          query: query,
          body: body,
          authenticated: authenticated,
          cancelled: cancelled,
        );
      } on ApiException catch (e) {
        final wait = e.retryAfter;
        if (method != 'GET' ||
            e.kind != ApiErrorKind.tooManyRequests ||
            wait == null ||
            wait > maxAutomaticRetryAfter ||
            attempt >= maxRateLimitRetries) {
          rethrow;
        }
        await (cancelled == null ? _sleep(wait) : Future.any([_sleep(wait), cancelled]));
      }
    }
  }

  Future<JsonReader> _jsonOnce(
    String method,
    List<String> path, {
    Map<String, Object> query = const {},
    Object? body,
    required bool authenticated,
    Future<void>? cancelled,
  }) async {
    final abort = Completer<void>();
    void stop() {
      if (!abort.isCompleted) abort.complete();
    }

    cancelled?.then((_) => stop(), onError: (_) => stop()).ignore();
    final request = http.AbortableRequest(method, _uri(path, query), abortTrigger: abort.future)
      ..followRedirects = false
      ..headers['Accept'] = 'application/json';
    if (body != null) {
      request.headers['Content-Type'] = 'application/json';
      request.bodyBytes = utf8.encode(jsonEncode(body));
    }
    if (authenticated) _authenticate(request);

    final http.Response response;
    try {
      final work = _http.send(request).then(http.Response.fromStream)..ignore();
      // Do not depend on the HTTP client honouring the abort trigger: stop
      // waiting as soon as the request is cancelled.
      final stopped = cancelled?.then<http.Response>((_) => throw _cancelledError)?..ignore();
      response = await (stopped == null ? work : Future.any([work, stopped])).timeout(timeout);
    } on TimeoutException {
      stop();
      throw ApiException(ApiErrorKind.timeout, ApiException.describe(ApiErrorKind.timeout, null));
    } catch (e) {
      stop();
      throw _transportError(e);
    }
    _captureCookie(response.headers);
    final status = response.statusCode;
    if (status < 200 || status >= 300) {
      throw _statusError(status, response.headers, response.bodyBytes);
    }
    if (status == 204 || response.bodyBytes.isEmpty) return JsonReader(const <String, Object?>{});
    final Object? decoded;
    try {
      decoded = jsonDecode(utf8.decode(response.bodyBytes));
    } on FormatException {
      throw ApiException.invalid('the response was not JSON');
    }
    return JsonReader(decoded);
  }

  static final RegExp _cookiePattern = RegExp('$sessionCookieName=([^;,\\s]*)');

  void _captureCookie(Map<String, String> headers) {
    if (!_handleCookies) return;
    final setCookie = headers['set-cookie'];
    if (setCookie == null) return;
    final match = _cookiePattern.firstMatch(setCookie);
    if (match == null) return;
    final value = match.group(1)!;
    sessionCookie = value.isEmpty ? null : value;
  }

  ApiException _statusError(int status, Map<String, String> headers, List<int> body) {
    if (status >= 300 && status < 400) {
      return ApiException(
        ApiErrorKind.redirect,
        ApiException.describe(ApiErrorKind.redirect, null),
        statusCode: status,
      );
    }
    return ApiException.fromResponse(status, headers, body);
  }

  ApiException _transportError(Object e) {
    if (e is ApiException) return e;
    if (e is http.RequestAbortedException) {
      return const ApiException(ApiErrorKind.cancelled, 'The request was cancelled.');
    }
    return ApiException(ApiErrorKind.network, ApiException.describe(ApiErrorKind.network, null));
  }
}
