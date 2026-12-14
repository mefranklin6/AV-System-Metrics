import 'dart:convert';

/// Broad categories of failures, from the server's problem `code` plus
/// conditions the client detects itself.
enum ApiErrorKind {
  badRequest,
  unauthorized,

  /// A wrong username or password (sign-in), or a wrong current password
  /// (password change).
  invalidCredentials,
  forbidden,
  notFound,
  methodNotAllowed,
  tooManyRequests,
  internal,
  unavailable,
  network,
  timeout,
  invalidResponse,
  redirect,
  cancelled,

  /// Sign-in succeeded, but the browser did not keep the session cookie,
  /// usually because the page was not loaded over HTTPS.
  cookieRejected,
  unknown,
}

/// A failed request. [message] is written for people; [detail] is the
/// server's own explanation, when it sent one.
class ApiException implements Exception {
  const ApiException(
    this.kind,
    this.message, {
    this.statusCode,
    this.code,
    this.detail,
    this.retryAfter,
  });

  final ApiErrorKind kind;
  final String message;

  /// HTTP status, when a response was received.
  final int? statusCode;

  /// The server's `code` member, such as `too_many_requests`.
  final String? code;

  /// The server's `detail` member with control characters removed and at
  /// most 200 characters long.
  final String? detail;

  /// The `Retry-After` header, when present.
  final Duration? retryAfter;

  /// True when signing in again (or a new token) is the only way forward.
  bool get needsSignIn => kind == ApiErrorKind.unauthorized || kind == ApiErrorKind.forbidden;

  /// True when the same request may succeed later without any change.
  bool get isTransient => switch (kind) {
    ApiErrorKind.network ||
    ApiErrorKind.timeout ||
    ApiErrorKind.unavailable ||
    ApiErrorKind.internal ||
    ApiErrorKind.tooManyRequests => true,
    _ => false,
  };

  /// Builds the exception for a non-2xx response. RFC 9457 problem
  /// documents carry `code` and `detail`; other bodies (proxy error pages)
  /// fall back to the status.
  factory ApiException.fromResponse(int status, Map<String, String> headers, List<int> body) {
    String? code;
    String? detail;
    try {
      final j = jsonDecode(utf8.decode(body, allowMalformed: true));
      if (j is Map) {
        if (j['code'] is String) code = j['code'] as String;
        if (j['detail'] is String) detail = sanitize(j['detail'] as String);
      }
    } on FormatException {
      // Not JSON.
    }
    Duration? retryAfter;
    final ra = int.tryParse(headers['retry-after']?.trim() ?? '');
    if (ra != null && ra >= 0) retryAfter = Duration(seconds: ra);
    final kind = kindFor(code, status);
    return ApiException(
      kind,
      describe(kind, retryAfter),
      statusCode: status,
      code: code,
      detail: detail,
      retryAfter: retryAfter,
    );
  }

  static ApiErrorKind kindFor(String? code, int status) {
    switch (code) {
      case 'bad_request':
        return ApiErrorKind.badRequest;
      case 'unauthorized':
        return ApiErrorKind.unauthorized;
      case 'invalid_credentials':
        return ApiErrorKind.invalidCredentials;
      case 'forbidden':
        return ApiErrorKind.forbidden;
      case 'not_found':
        return ApiErrorKind.notFound;
      case 'method_not_allowed':
        return ApiErrorKind.methodNotAllowed;
      case 'too_many_requests':
        return ApiErrorKind.tooManyRequests;
      case 'internal':
        return ApiErrorKind.internal;
      case 'unavailable':
        return ApiErrorKind.unavailable;
    }
    switch (status) {
      case 400:
      case 414:
      case 431:
        return ApiErrorKind.badRequest;
      case 401:
        return ApiErrorKind.unauthorized;
      case 403:
        return ApiErrorKind.forbidden;
      case 404:
        return ApiErrorKind.notFound;
      case 405:
        return ApiErrorKind.methodNotAllowed;
      case 429:
        return ApiErrorKind.tooManyRequests;
      case 502:
      case 503:
      case 504:
        return ApiErrorKind.unavailable;
    }
    return status >= 500 ? ApiErrorKind.internal : ApiErrorKind.unknown;
  }

  /// A default message for people. Apps may write their own per [kind].
  static String describe(ApiErrorKind kind, Duration? retryAfter) {
    switch (kind) {
      case ApiErrorKind.badRequest:
        return 'The server could not accept the request.';
      case ApiErrorKind.unauthorized:
        return 'You are signed out, or the token is missing.';
      case ApiErrorKind.invalidCredentials:
        return 'The username or password is not correct.';
      case ApiErrorKind.forbidden:
        return 'Access was denied. Your network may not be allowed, or the '
            'token is not valid.';
      case ApiErrorKind.notFound:
        return 'Not found.';
      case ApiErrorKind.methodNotAllowed:
        return 'The server does not allow this request.';
      case ApiErrorKind.tooManyRequests:
        final wait = retryAfter == null ? 'a few minutes' : waitText(retryAfter);
        return 'Too many requests or sign-in attempts. Wait $wait and try again.';
      case ApiErrorKind.internal:
        return 'The server had an internal error.';
      case ApiErrorKind.unavailable:
        return 'The server is temporarily unavailable.';
      case ApiErrorKind.network:
        return 'Could not connect to the server.';
      case ApiErrorKind.timeout:
        return 'The server did not respond in time.';
      case ApiErrorKind.invalidResponse:
        return 'The server sent data the app could not read.';
      case ApiErrorKind.redirect:
        return 'The server answered with a redirect. Enter its final address.';
      case ApiErrorKind.cancelled:
        return 'The request was cancelled.';
      case ApiErrorKind.cookieRejected:
        return 'The password was accepted, but this browser did not keep the '
            'sign-in. Browsers keep it only when the page address starts with '
            'https://. Open the page with https:// and sign in again.';
      case ApiErrorKind.unknown:
        return 'The server returned an unexpected response.';
    }
  }

  /// `1 second`, `30 seconds`, `1 minute`, `15 minutes` (rounded up).
  static String waitText(Duration d) {
    final s = d.inSeconds < 0 ? 0 : d.inSeconds;
    if (s < 60) return s == 1 ? '1 second' : '$s seconds';
    final m = (s + 59) ~/ 60;
    return m == 1 ? '1 minute' : '$m minutes';
  }

  static String sanitize(String s) {
    final cleaned = s.replaceAll(RegExp(r'[\x00-\x1F\x7F]'), ' ');
    return cleaned.length > 200 ? '${cleaned.substring(0, 200)}…' : cleaned;
  }

  static ApiException invalid(String why) => ApiException(
    ApiErrorKind.invalidResponse,
    'The server sent data the app could not read ($why). Check that the '
    'address points to an AV System Metrics API server.',
  );

  @override
  String toString() =>
      'ApiException(${kind.name}${statusCode == null ? '' : ', $statusCode'}'
      '${code == null ? '' : ', $code'}): $message';
}
