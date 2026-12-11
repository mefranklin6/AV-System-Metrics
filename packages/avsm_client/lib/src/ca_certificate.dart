import 'dart:convert';

import 'package:crypto/crypto.dart';

/// A certificate authority the app has been asked to trust, such as the one
/// a server with `TLS_MODE=self-signed` serves at `/ca.crt`.
class CaCertificate {
  CaCertificate._(this.pem, this.der);

  /// Parses one PEM `CERTIFICATE` block. Throws a [FormatException] with a
  /// message for people when [pem] is not exactly one certificate.
  factory CaCertificate.parse(String pem) {
    final blocks = RegExp(
      r'-----BEGIN CERTIFICATE-----([A-Za-z0-9+/=\s]+)-----END CERTIFICATE-----',
    ).allMatches(pem).toList();
    if (blocks.length != 1) {
      throw const FormatException('The file is not a single PEM certificate.');
    }
    final body = blocks.single.group(1)!.replaceAll(RegExp(r'\s'), '');
    final List<int> der;
    try {
      der = base64.decode(body);
    } on FormatException {
      throw const FormatException('The certificate is damaged.');
    }
    if (der.length < 64) {
      throw const FormatException('The certificate is damaged.');
    }
    return CaCertificate._(blocks.single.group(0)!, der);
  }

  /// The single PEM block.
  final String pem;
  final List<int> der;

  /// SHA-256 of the certificate, `AB:CD:…`, in the format the server logs
  /// (`docker compose logs avsm-api | grep fingerprint`).
  String get sha256Fingerprint => sha256
      .convert(der)
      .bytes
      .map((b) => b.toRadixString(16).padLeft(2, '0').toUpperCase())
      .join(':');
}
