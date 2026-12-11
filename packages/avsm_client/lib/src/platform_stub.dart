// Web: the browser handles certificates and the session cookie.

import 'package:http/http.dart' as http;

import 'ca_certificate.dart';

const bool platformHandlesCookies = true;

http.Client createPlatformClient({CaCertificate? trustedCa}) => http.Client();

Future<CaCertificate> downloadServerCa(Uri baseUrl) => throw UnsupportedError(
  'In a web browser, install the certificate authority in the operating '
  'system or browser instead.',
);
