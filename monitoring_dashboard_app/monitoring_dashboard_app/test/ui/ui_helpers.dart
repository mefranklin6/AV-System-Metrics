import 'dart:convert';

import 'package:avsm_client/avsm_client.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:http/http.dart' as http;
import 'package:http/testing.dart';
import 'package:material_ui/material_ui.dart';
import 'package:monitoring_dashboard_app/app.dart';
import 'package:monitoring_dashboard_app/state/live_state.dart';
import 'package:monitoring_dashboard_app/state/session_state.dart';
import 'package:monitoring_dashboard_app/state/settings_state.dart';
import 'package:monitoring_dashboard_app/ui/clock.dart';
import 'package:monitoring_dashboard_app/ui/sign_in_screen.dart';
import 'package:shared_preferences/shared_preferences.dart';

import '../helpers.dart';

final server = Uri.parse('https://avsm.example.edu:8443');

class Dashboard {
  Dashboard(this.source, this.settings, this.session);
  final FakeSource source;
  final SettingsState settings;
  final SessionState session;
  LiveState? live;
}

Future<void> setSize(WidgetTester tester, Size size) async {
  tester.view.physicalSize = size;
  tester.view.devicePixelRatio = 1;
  addTearDown(tester.view.reset);
}

/// `GET /api/v1/info` from the fake server.
final serverInfo = {
  'server_time': iso(now),
  'activity_range': {'first_event': iso(now), 'last_event': iso(now)},
  'heartbeat_purge': {'enabled_status': 'succeeded', 'retention_days': 30, 'finished_at': iso(now)},
  'tls': {'mode': 'self-signed', 'expires_at': null},
  'monitor': {'state': 'ready', 'since': iso(now), 'rooms': 2},
};

/// Pumps the app signed in to a fake server.
Future<Dashboard> pumpDashboard(
  WidgetTester tester, {
  Size size = const Size(1280, 900),
  double textScale = 1,
  bool signedIn = true,
  bool web = true,
  CaDownloader? downloadCa,
  FakeSource? source,
  Map<String, Object> preferences = const {},
}) async {
  await setSize(tester, size);
  SharedPreferences.setMockInitialValues({'text_scale': textScale, ...preferences});
  final settings = await SettingsState.load();
  // Like a browser, the fake server keeps the session from a sign-in.
  var hasSession = signedIn;
  final session = SessionState(
    settings: settings,
    servedFrom: web ? server : null,
    clientFactory: (base, {token, trustedCa}) => AvsmClient(
      baseUrl: base,
      token: token,
      handleCookies: false,
      httpClient: MockClient(
        (r) async => r.url.path == '/api/v1/info' && hasSession
            ? http.Response(
                jsonEncode(serverInfo),
                200,
                headers: {'content-type': 'application/json'},
              )
            : (hasSession = hasSession || r.url.path == '/auth/login')
            ? http.Response(
                jsonEncode({
                  'username': 'alice',
                  'expires_at': iso(now),
                  'idle_timeout_seconds': 3600,
                }),
                200,
                headers: {'content-type': 'application/json'},
              )
            : http.Response(
                jsonEncode({'code': 'unauthorized'}),
                401,
                headers: {'content-type': 'application/json'},
              ),
      ),
    ),
  );
  final d = Dashboard(source ?? FakeSource(), settings, session);
  await session.restore();
  await tester.pumpWidget(
    DashboardApp(
      settings: settings,
      session: session,
      clock: NowClock.fixed(now),
      liveFactory: (_) => d.live = LiveState(LiveStatusSync(d.source))..start(),
      signIn: SignInScreen(downloadCa: downloadCa ?? (_) async => throw UnimplementedError()),
    ),
  );
  await settle(tester);
  return d;
}

Future<void> settle(WidgetTester tester) async {
  for (var i = 0; i < 5; i++) {
    await tester.pump(const Duration(milliseconds: 50));
  }
}

Future<void> expectAccessible(WidgetTester tester) async {
  await expectLater(tester, meetsGuideline(textContrastGuideline));
  await expectLater(tester, meetsGuideline(labeledTapTargetGuideline));
  await expectLater(tester, meetsGuideline(androidTapTargetGuideline));
}

/// Scrolls the list inside [within] (the first list by default) until
/// [target] is built and visible.
Future<void> reveal(WidgetTester tester, Finder target, {Finder? within}) async {
  final lists = find.byWidgetPredicate((widget) => widget is ScrollView);
  final list = within == null ? lists.first : find.descendant(of: within, matching: lists);
  await tester.scrollUntilVisible(
    target,
    300,
    scrollable: find.descendant(of: list, matching: find.byType(Scrollable)).first,
  );
  await settle(tester);
}
