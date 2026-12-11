/// Server address and token checks shared by the apps.
abstract final class ServerAddress {
  /// Validates and normalises a server address typed by a person. Throws a
  /// [FormatException] whose message is written for people.
  static Uri parse(String input) {
    final trimmed = input.trim();
    if (trimmed.isEmpty) {
      throw const FormatException('Enter the server address.');
    }
    final uri = Uri.tryParse(trimmed);
    if (uri == null || !uri.hasScheme || uri.host.isEmpty) {
      throw const FormatException(
        'Enter a full address that starts with '
        'https://, such as https://avsm.example.edu:8443',
      );
    }
    if (uri.scheme != 'https' && uri.scheme != 'http') {
      throw const FormatException('The address must start with https:// or http://');
    }
    if (uri.userInfo.isNotEmpty) {
      throw const FormatException('Do not put a user name or password in the address.');
    }
    if (uri.hasQuery || uri.hasFragment) {
      throw const FormatException(
        'Remove the ? or # part from the address; enter only the server root.',
      );
    }
    final segments = uri.pathSegments.where((s) => s.isNotEmpty).toList();
    return Uri(
      scheme: uri.scheme,
      host: uri.host,
      port: uri.hasPort ? uri.port : null,
      pathSegments: segments.isEmpty ? null : segments,
    );
  }

  /// True when [uri] would send credentials unencrypted over a network:
  /// plain `http` to anything other than this computer.
  static bool isInsecure(Uri uri) => uri.scheme == 'http' && !isLoopbackHost(uri.host);

  static final RegExp _ipv4 = RegExp(r'^(\d{1,3})\.(\d{1,3})\.(\d{1,3})\.(\d{1,3})$');

  /// True only for `localhost` and loopback IP literals (127.0.0.0/8 and
  /// ::1). A name such as `127.0.0.1.example.org` may resolve anywhere.
  static bool isLoopbackHost(String host) {
    var h = host.toLowerCase();
    if (h.endsWith('.')) h = h.substring(0, h.length - 1);
    if (h == 'localhost') return true;
    if (h.startsWith('[') && h.endsWith(']')) h = h.substring(1, h.length - 1);
    final v4 = _ipv4.firstMatch(h);
    if (v4 != null) {
      for (var i = 1; i <= 4; i++) {
        final part = v4.group(i)!;
        // Leading zeros can mean octal to some resolvers.
        if (part.length > 1 && part.startsWith('0')) return false;
        if (int.parse(part) > 255) return false;
      }
      return v4.group(1) == '127';
    }
    if (h.contains(':')) {
      try {
        final bytes = Uri.parseIPv6Address(h);
        for (var i = 0; i < 15; i++) {
          if (bytes[i] != 0) return false;
        }
        return bytes[15] == 1;
      } on FormatException {
        return false;
      }
    }
    return false;
  }

  /// Server limits on API tokens (Self_Hosted/api/config.go).
  static const int minTokenLength = 32;
  static const int maxTokenLength = 512;

  /// Returns a problem with [token] written for people, or null. Tokens are
  /// printable ASCII without whitespace, so they cannot inject headers.
  static String? tokenProblem(String token) {
    if (token.isEmpty) return 'Enter the API token.';
    for (final c in token.codeUnits) {
      if (c <= 0x20 || c >= 0x7F) {
        return 'The token contains spaces or unsupported characters. '
            'Paste it again without extra spaces or line breaks.';
      }
    }
    if (token.contains(',')) {
      return 'Enter only one token.';
    }
    if (token.length > maxTokenLength) {
      return 'The token is too long (at most $maxTokenLength characters).';
    }
    if (token.length < minTokenLength) {
      return 'The token is too short (at least $minTokenLength characters). '
          'Check that you copied all of it.';
    }
    for (final c in token.codeUnits) {
      final ok =
          (c >= 0x30 && c <= 0x39) ||
          (c >= 0x41 && c <= 0x5A) ||
          (c >= 0x61 && c <= 0x7A) ||
          '._~+/=-'.codeUnits.contains(c);
      if (!ok) {
        return 'The token contains a character the server never uses in '
            'tokens. Check that you copied only the token.';
      }
    }
    return null;
  }
}
