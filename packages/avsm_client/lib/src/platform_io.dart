// Desktop and mobile: certificates are checked by Dart, and the session
// cookie must be kept by the app.

import 'dart:async';
import 'dart:convert';
import 'dart:io';

import 'package:http/http.dart' as http;
import 'package:http/io_client.dart';

import 'ca_certificate.dart';
import 'errors.dart';

const bool platformHandlesCookies = false;

/// A client that trusts the system's certificate authorities plus
/// [trustedCa], when given.
http.Client createPlatformClient({CaCertificate? trustedCa}) {
  final context = SecurityContext(withTrustedRoots: true);
  if (trustedCa != null) {
    context.setTrustedCertificatesBytes(utf8.encode(trustedCa.pem));
  }
  final client = HttpClient(context: context)
    ..connectionTimeout = const Duration(seconds: 15)
    ..idleTimeout = const Duration(seconds: 30);
  return IOClient(client);
}

/// Downloads `/ca.crt` without checking the server's certificate, because
/// that certificate is signed by the authority being downloaded. The
/// caller must show [CaCertificate.sha256Fingerprint] and have a person
/// compare it with the one in the server log before trusting it.
Future<CaCertificate> downloadServerCa(Uri baseUrl) async {
  final client = HttpClient()
    ..connectionTimeout = const Duration(seconds: 15)
    ..badCertificateCallback = (cert, host, port) => true;
  try {
    final uri = baseUrl.replace(
      pathSegments: [...baseUrl.pathSegments.where((s) => s.isNotEmpty), 'ca.crt'],
    );
    final request = await client.getUrl(uri);
    request.followRedirects = false;
    final response = await request.close().timeout(const Duration(seconds: 30));
    final body = await response
        .fold<List<int>>([], (all, chunk) {
          if (all.length + chunk.length > 64 * 1024) {
            throw ApiException.invalid('the certificate is too large');
          }
          return all..addAll(chunk);
        })
        .timeout(const Duration(seconds: 30));
    if (response.statusCode == 404) {
      throw const ApiException(
        ApiErrorKind.notFound,
        'This server does not offer a certificate authority to download. '
        'It uses a certificate from your organisation or a proxy.',
        statusCode: 404,
      );
    }
    if (response.statusCode != 200) {
      final headers = <String, String>{};
      response.headers.forEach((k, v) => headers[k] = v.join(','));
      throw ApiException.fromResponse(response.statusCode, headers, body);
    }
    try {
      return CaCertificate.parse(utf8.decode(body, allowMalformed: true));
    } on FormatException catch (e) {
      throw ApiException.invalid(e.message);
    }
  } on SocketException {
    throw const ApiException(ApiErrorKind.network, 'Could not connect to the server.');
  } on HandshakeException {
    throw const ApiException(
      ApiErrorKind.network,
      'Could not start a secure connection to the server.',
    );
  } on TimeoutException {
    throw const ApiException(ApiErrorKind.timeout, 'The server did not respond in time.');
  } finally {
    client.close(force: true);
  }
}
