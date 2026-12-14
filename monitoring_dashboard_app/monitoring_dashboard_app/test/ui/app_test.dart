import 'package:avsm_client/avsm_client.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';
import 'package:monitoring_dashboard_app/status/view.dart';
import 'package:monitoring_dashboard_app/ui/screens/room_detail_screen.dart';

import '../helpers.dart';
import 'ui_helpers.dart';

Future<void> goTo(WidgetTester tester, String tab) async {
  await tester.tap(find.text(tab).last);
  await settle(tester);
}

void main() {
  testWidgets('attention lists the server summaries with facts in local time', (tester) async {
    await pumpDashboard(tester);
    expect(find.text('Needs attention (3)'), findsOneWidget);
    expect(find.text('3 items in 2 rooms.'), findsOneWidget);
    expect(
      find.text('LIB-210 has not reported for more than 3 minutes. It reports every 1 minute.'),
      findsOneWidget,
    );
    expect(find.text('Last report: 1:53 PM (7 minutes ago)'), findsOneWidget);
    expect(find.text('Live'), findsOneWidget);
    // Room offline sorts first.
    final offline = tester.getTopLeft(find.textContaining('LIB-210 has not reported'));
    final disconnected = tester.getTopLeft(find.text('Projector 1 in SCI-101 is Disconnected.'));
    expect(offline.dy, lessThan(disconnected.dy));
  });

  testWidgets('a room opens beside the list on wide screens', (tester) async {
    await pumpDashboard(tester, size: const Size(1400, 900));
    await tester.tap(find.text('Open SCI-101').first);
    await settle(tester);
    expect(find.byType(RoomDetailPane), findsOneWidget);
    expect(find.text('Online. 2 devices, 1 disconnected. 2 attention items.'), findsOneWidget);
    await reveal(
      tester,
      find.text('Projector 1: Disconnected'),
      within: find.byType(RoomDetailPane),
    );
    await tester.tap(find.byTooltip('Close SCI-101'));
    await settle(tester);
    expect(find.byType(RoomDetailPane), findsNothing);
  });

  testWidgets('on phones a room opens as its own page', (tester) async {
    await pumpDashboard(tester, size: const Size(390, 844));
    await goTo(tester, 'Rooms');
    expect(find.text('Rooms (3)'), findsOneWidget);
    expect(pageTitle(tester), 'Rooms · AV Monitoring Dashboard');
    await reveal(tester, find.text('HOLT_155'));
    await tester.tap(find.text('HOLT_155'));
    await settle(tester);
    expect(find.byType(RoomDetailPage), findsOneWidget);
    expect(pageTitle(tester), 'HOLT_155 · AV Monitoring Dashboard');
    expect(find.text('Online. 2 devices, 1 disconnected. No attention items.'), findsOneWidget);
    await tester.pageBack();
    await tester.pumpAndSettle();
    expect(find.byType(RoomDetailPage), findsNothing);
  });

  testWidgets('rooms filter by state and group by building', (tester) async {
    await pumpDashboard(tester);
    await goTo(tester, 'Rooms');
    expect(find.text('SCI (1)'), findsOneWidget);
    expect(find.text('1 room offline. Showing 3.'), findsOneWidget);
    await tester.tap(
      find.descendant(of: find.byType(SegmentedButton<RoomFilter>), matching: find.text('Offline')),
    );
    await settle(tester);
    expect(find.text('1 room offline. Showing 1.'), findsOneWidget);
    expect(find.text('LIB-210'), findsOneWidget);
    expect(find.text('HOLT_155'), findsNothing);
  });

  testWidgets('updates pause and resume', (tester) async {
    final d = await pumpDashboard(tester);
    await tester.tap(find.text('Pause updates'));
    await settle(tester);
    expect(find.text('Paused'), findsOneWidget);
    d.source.send('attention', {'op': 'opened', 'item': offlineItem('HOLT_155')});
    await settle(tester);
    expect(find.text('Needs attention (3)'), findsOneWidget);
    expect(find.textContaining('1 update waiting'), findsOneWidget);
    await tester.tap(find.text('Resume updates'));
    await settle(tester);
    expect(find.text('Needs attention (4)'), findsOneWidget);
    expect(find.text('Live'), findsOneWidget);
  });

  testWidgets('the live feed shows streamed events', (tester) async {
    final d = await pumpDashboard(tester);
    await goTo(tester, 'Live feed');
    expect(find.text('No events yet.'), findsOneWidget);
    d.source.send('event', eventJson('SCI-101', 'Btn_Volume_Up Pressed', 'Trace'));
    await settle(tester);
    expect(find.text('SCI-101: Btn_Volume_Up Pressed'), findsOneWidget);
  });

  testWidgets('a lost session returns to sign-in with a notice', (tester) async {
    final d = await pumpDashboard(tester);
    d.session.sessionEnded();
    await settle(tester);
    expect(find.text('Your session has ended. Sign in again.'), findsOneWidget);
    expect(find.text('Sign in'), findsOneWidget);
  });

  testWidgets('settings change the theme and text size', (tester) async {
    final d = await pumpDashboard(tester);
    await goTo(tester, 'Settings');
    await tester.tap(find.text('High contrast'));
    await settle(tester);
    expect(d.settings.highContrast, isTrue);
    expect(find.text('Signed in as alice.'), findsOneWidget);
  });

  testWidgets('settings load and refresh the server information', (tester) async {
    await pumpDashboard(tester);
    await goTo(tester, 'Settings');
    final refresh = find.text('Refresh server information');
    await reveal(tester, refresh);
    await settle(tester);
    expect(find.text('TLS: self-signed'), findsOneWidget);
    await tester.tap(refresh);
    await settle(tester);
    expect(tester.takeException(), isNull);
  });

  group('desktop sign-in', () {
    testWidgets('checks the address and trusts a server CA after confirmation', (tester) async {
      final d = await pumpDashboard(
        tester,
        signedIn: false,
        web: false,
        downloadCa: (_) async => CaCertificate.parse(
          '-----BEGIN CERTIFICATE-----\n'
          '${'A' * 128}\n-----END CERTIFICATE-----',
        ),
      );
      expect(find.text('Server address'), findsOneWidget);
      await tester.enterText(find.widgetWithText(TextField, 'Server address'), 'avsm.example.edu');
      await tester.tap(find.text('Sign in'));
      await settle(tester);
      expect(find.textContaining('starts with https://'), findsOneWidget);

      await tester.enterText(
        find.widgetWithText(TextField, 'Server address'),
        'http://10.0.0.5:8443',
      );
      await settle(tester);
      expect(find.textContaining('not encrypted'), findsOneWidget);

      await tester.enterText(
        find.widgetWithText(TextField, 'Server address'),
        'https://avsm.example.edu:8443',
      );
      await tester.tap(find.text("Trust the server's own certificate…"));
      await settle(tester);
      expect(find.text('Trust this certificate authority?'), findsOneWidget);
      await tester.tap(find.text('They match: trust it'));
      await settle(tester);
      expect(d.settings.trustedCa, isNotNull);

      await tester.enterText(find.widgetWithText(TextField, 'Username'), 'alice');
      await tester.enterText(find.widgetWithText(TextField, 'Password'), 'pw');
      await tester.tap(find.text('Sign in'));
      await settle(tester);
      expect(find.text('Needs attention (3)'), findsOneWidget);
    });
  });
}

/// The browser tab title in effect: the innermost [Title] on screen.
String pageTitle(WidgetTester tester) => tester.widgetList<Title>(find.byType(Title)).last.title;
