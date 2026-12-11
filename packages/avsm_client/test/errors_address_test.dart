import 'dart:convert';

import 'package:avsm_client/avsm_client.dart';
import 'package:test/test.dart';

void main() {
  test('reads problem documents and Retry-After', () {
    final e = ApiException.fromResponse(
      429,
      {'retry-after': '5'},
      utf8.encode(
        jsonEncode({
          'type': 'about:blank',
          'status': 429,
          'code': 'too_many_requests',
          'detail': 'Too many live streams are open.\nClose one.',
        }),
      ),
    );
    expect(e.kind, ApiErrorKind.tooManyRequests);
    expect(e.retryAfter, const Duration(seconds: 5));
    expect(e.detail, 'Too many live streams are open. Close one.');
    expect(e.message, contains('5 seconds'));
    expect(e.isTransient, isTrue);

    final login = ApiException.fromResponse(401, {}, utf8.encode('{"code":"invalid_credentials"}'));
    expect(login.kind, ApiErrorKind.invalidCredentials);
    expect(login.needsSignIn, isFalse);

    final proxy = ApiException.fromResponse(502, {}, utf8.encode('<html>Bad Gateway</html>'));
    expect(proxy.kind, ApiErrorKind.unavailable);
    expect(proxy.detail, isNull);
    expect(ApiException.fromResponse(401, {}, const []).needsSignIn, isTrue);
  });

  test('parses server addresses', () {
    expect(
      ServerAddress.parse(' https://avsm.example.edu:8443/ ').toString(),
      'https://avsm.example.edu:8443',
    );
    expect(
      ServerAddress.parse('https://av.example.edu/api/').toString(),
      'https://av.example.edu/api',
    );
    for (final bad in ['', 'avsm.example.edu', 'ftp://x', 'https://u:p@x', 'https://x/?a=1']) {
      expect(() => ServerAddress.parse(bad), throwsFormatException, reason: bad);
    }
    expect(ServerAddress.isInsecure(Uri.parse('http://10.0.0.5:8443')), isTrue);
    expect(ServerAddress.isInsecure(Uri.parse('http://127.0.0.1:8443')), isFalse);
    expect(ServerAddress.isLoopbackHost('[::1]'), isTrue);
    expect(ServerAddress.isLoopbackHost('127.0.0.1.example.org'), isFalse);
    expect(ServerAddress.isLoopbackHost('0127.0.0.1'), isFalse);
  });

  test('checks tokens', () {
    expect(ServerAddress.tokenProblem('avsm_${'a' * 43}'), isNull);
    expect(ServerAddress.tokenProblem(''), isNotNull);
    expect(ServerAddress.tokenProblem('a' * 31), contains('too short'));
    expect(ServerAddress.tokenProblem('${'a' * 40}\n'), contains('spaces'));
    expect(ServerAddress.tokenProblem('${'a' * 40}!'), contains('character'));
  });

  test('parses a CA certificate and its fingerprint', () {
    // Any DER bytes work for the fingerprint; a real certificate is tested
    // against the server by the integration test.
    final der = List<int>.generate(100, (i) => i);
    final pem = '-----BEGIN CERTIFICATE-----\n${base64.encode(der)}\n-----END CERTIFICATE-----\n';
    final ca = CaCertificate.parse(pem);
    expect(ca.der, der);
    expect(ca.sha256Fingerprint, matches(RegExp(r'^([0-9A-F]{2}:){31}[0-9A-F]{2}$')));
    expect(() => CaCertificate.parse('$pem$pem'), throwsFormatException);
    expect(() => CaCertificate.parse('not a certificate'), throwsFormatException);
  });
}
