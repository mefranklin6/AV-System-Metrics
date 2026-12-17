import 'package:avsm_client/avsm_client.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';
import 'package:monitoring_dashboard_app/ui/navigation.dart';
import 'package:monitoring_dashboard_app/ui/screens/room_detail_screen.dart';

import '../helpers.dart';
import 'ui_helpers.dart';

Future<void> goTo(WidgetTester tester, String tab) async {
  await tester.tap(find.text(tab).last);
  await settle(tester);
}

void main() {
  testWidgets('Home summarizes current rooms and issues and links to the lists', (tester) async {
    final d = await pumpDashboard(
      tester,
      source: FakeSource(
        clients: [
          clientJson('SCI-101', disconnected: 1),
          clientJson('LIB-210', presence: 'offline'),
          clientJson('HOLT_155', presence: 'no_heartbeats'),
        ],
      ),
    );
    expect(pageTitle(tester), 'Home · AV Monitoring Dashboard');
    expect(find.text('3 rooms'), findsOneWidget);
    expect(find.text('1 online'), findsOneWidget);
    expect(find.text('1 offline'), findsOneWidget);
    expect(find.text('1 with unknown presence'), findsOneWidget);
    expect(
      tester
          .widgetList<LinearProgressIndicator>(find.byType(LinearProgressIndicator))
          .map((bar) => bar.value),
      [1 / 3, 1 / 3, 1 / 3],
    );
    expect(find.text('6 devices reported · 1 disconnected'), findsOneWidget);
    expect(find.text('3 issues in 2 rooms'), findsOneWidget);
    d.source.send('attention', {'op': 'opened', 'item': offlineItem('HOLT_155')});
    await settle(tester);
    expect(find.text('4 issues in 3 rooms'), findsOneWidget);
    await tester.tap(find.text('View attention'));
    await settle(tester);
    expect(find.text('Needs attention (4)'), findsOneWidget);
    await goTo(tester, 'Home');
    await tester.tap(find.text('View rooms'));
    await settle(tester);
    expect(find.text('Rooms (3)'), findsOneWidget);
  });

  testWidgets('bulk building actions affect the current search results', (tester) async {
    await pumpDashboard(tester);
    await goTo(tester, 'Rooms');
    await tester.tap(find.text('Collapse all'));
    await settle(tester);
    expect(find.text('1 room offline. Showing 0.'), findsOneWidget);
    expect(find.text('LIB-210'), findsNothing);
    expect(find.text('SCI (1)'), findsOneWidget);

    final search = find.widgetWithText(TextField, 'Search rooms or buildings');
    await tester.enterText(search, 'LIB');
    await settle(tester);
    expect(find.text('LIB-210'), findsOneWidget);
    await tester.tap(find.text('Collapse all'));
    await settle(tester);
    expect(find.text('LIB-210'), findsNothing);
    await tester.tap(find.text('Expand all'));
    await settle(tester);
    expect(find.text('LIB-210'), findsOneWidget);
    expect(find.text('SCI-101'), findsNothing);

    await tester.enterText(search, '');
    await settle(tester);
    expect(find.text('LIB-210'), findsNothing);
    await tester.tap(find.text('Expand all'));
    await settle(tester);
    expect(find.text('1 room offline. Showing 3.'), findsOneWidget);
  });

  testWidgets('building groups collapse and search still reveals matching rooms', (tester) async {
    await pumpDashboard(tester);
    await goTo(tester, 'Rooms');
    final building = find.text('SCI (1)');
    await tester.tap(building);
    await settle(tester);
    expect(find.text('SCI-101'), findsNothing);
    expect(find.text('LIB-210'), findsOneWidget);
    expect(find.text('1 room offline. Showing 2.'), findsOneWidget);
    final search = find.widgetWithText(TextField, 'Search rooms or buildings');
    await tester.enterText(search, 'SCI');
    await settle(tester);
    expect(find.text('SCI-101'), findsOneWidget);
    await tester.enterText(search, '');
    await settle(tester);
    expect(find.text('SCI-101'), findsNothing);
    await tester.tap(building);
    await settle(tester);
    expect(find.text('SCI-101'), findsOneWidget);
  });

  testWidgets('Rooms shows system power and detail shows device power as on and off', (
    tester,
  ) async {
    await pumpDashboard(
      tester,
      source: FakeSource(
        clients: [
          clientJson('SCI-101'),
          clientJson('LIB-210', presence: 'offline')
            ..['system_power'] = {'state': 'Stopped', 'since': iso(now), 'source': 'event'},
          clientJson('HOLT_155')..['system_power'] = null,
        ],
      ),
    );
    await goTo(tester, 'Rooms');
    expect(find.widgetWithText(ListTile, 'Online').first, findsOneWidget);
    expect(find.widgetWithText(ListTile, 'System on'), findsOneWidget);
    final offline = find.widgetWithText(ListTile, 'Offline');
    expect(find.descendant(of: offline, matching: find.text('System off')), findsOneWidget);
    expect(find.text('System power not reported'), findsOneWidget);
    await tester.tap(find.text('SCI-101'));
    await tester.pumpAndSettle();
    await reveal(tester, find.text('Off'), within: find.byType(RoomDetailPane));
    expect(find.text('On'), findsWidgets);
    expect(find.text('Off'), findsOneWidget);
  });

  testWidgets('Rooms and detail show the main display source when one is reported', (tester) async {
    await pumpDashboard(
      tester,
      source: FakeSource(
        clients: [
          clientJson('SCI-101', mainSource: 'Lectern PC'),
          clientJson('LIB-210'),
        ],
      ),
    );
    await goTo(tester, 'Rooms');
    final withSource = find.widgetWithText(ListTile, 'SCI-101');
    expect(
      find.descendant(of: withSource, matching: find.text('Source: Lectern PC')),
      findsOneWidget,
    );
    expect(find.textContaining('Source:'), findsOneWidget);
    await tester.tap(find.text('SCI-101'));
    await tester.pumpAndSettle();
    final pane = find.byType(RoomDetailPane);
    expect(find.descendant(of: pane, matching: find.text('Main display source')), findsOneWidget);
    expect(find.descendant(of: pane, matching: find.text('Lectern PC')), findsOneWidget);
  });

  testWidgets('attention lists the server summaries with facts in local time', (tester) async {
    await pumpDashboard(tester);
    await goTo(tester, 'Attention');
    expect(find.text('Needs attention (3)'), findsOneWidget);
    expect(find.text('3 items in 2 rooms.'), findsOneWidget);
    expect(
      tester.getTopLeft(find.text('LIB-210')).dy,
      lessThan(tester.getTopLeft(find.text('SCI-101 · Projector 1').first).dy),
    );
    await tester.tap(find.text('Issue details').first);
    await settle(tester);
    expect(
      find.text('LIB-210 has not reported for more than 3 minutes. It reports every 1 minute.'),
      findsOneWidget,
    );
    expect(find.text('Last report: 1:53 PM (7 minutes ago)'), findsOneWidget);
    expect(find.text('Live'), findsOneWidget);
  });

  testWidgets('wide windows use a dedicated room page and restore focus', (tester) async {
    await pumpDashboard(tester, size: const Size(1400, 900));
    await goTo(tester, 'Attention');
    final open = find.widgetWithText(TextButton, 'Open SCI-101').first;
    final opener = tester.widget<TextButton>(open).focusNode!;
    await tester.tap(open);
    await tester.pumpAndSettle();
    expect(find.byType(RoomDetailPage), findsOneWidget);
    expect(find.text('Needs attention (3)'), findsNothing);
    expect(find.text('Online. 2 devices, 1 disconnected. 2 attention items.'), findsOneWidget);
    await reveal(
      tester,
      find.text('Projector 1: Disconnected'),
      within: find.byType(RoomDetailPane),
    );
    await tester.tap(find.text('Back to Attention'));
    await tester.pumpAndSettle();
    expect(find.byType(RoomDetailPage), findsNothing);
    expect(opener.hasFocus, isTrue);
  });

  testWidgets('return focuses the list heading when the issue closes', (tester) async {
    final d = await pumpDashboard(tester);
    await goTo(tester, 'Attention');
    await tester.tap(find.text('Open LIB-210'));
    await tester.pumpAndSettle();
    expect(find.textContaining('Last server contact'), findsOneWidget);
    await tester.tap(find.text('Pause updates'));
    await settle(tester);
    expect(find.text('Paused'), findsOneWidget);
    d.source.send('attention', {'op': 'closed', 'item': offlineItem('LIB-210')});
    await tester.tap(find.text('Resume updates'));
    await settle(tester);

    await tester.tap(find.text('Back to Attention'));
    await tester.pumpAndSettle();
    expect(find.text('Open LIB-210'), findsNothing);
    expect(FocusManager.instance.primaryFocus?.debugLabel, 'Attention list heading');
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
    await tester.tap(find.text('Back to Rooms'));
    await tester.pumpAndSettle();
    expect(find.byType(RoomDetailPage), findsNothing);
  });

  testWidgets('browser navigation returns to the filtered list and reopens the room', (
    tester,
  ) async {
    await pumpDashboard(tester, size: const Size(390, 844));
    await goTo(tester, 'Attention');
    final search = find.byType(TextField);
    await tester.enterText(search, 'LIB');
    await settle(tester);
    await reveal(tester, find.text('Open LIB-210'));
    final list = tester.state<ScrollableState>(find.byType(Scrollable).first).position;
    final offset = list.pixels;
    final history =
        tester.widget<MaterialApp>(find.byType(MaterialApp)).routerDelegate! as DashboardHistory;
    final router = Router.of(tester.element(search));
    final provider = router.routeInformationProvider! as PlatformRouteInformationProvider;
    final dashboard = history.currentConfiguration;
    await tester.tap(find.text('Open LIB-210'));
    await tester.pumpAndSettle();
    final room = history.currentConfiguration;
    expect(room.uri, dashboard.uri);
    expect(room.state, isNotNull);

    await provider.didPushRouteInformation(dashboard);
    await tester.pumpAndSettle();
    expect(find.byType(RoomDetailPage), findsNothing);
    expect(tester.widget<TextField>(search).controller!.text, 'LIB');
    expect(list.pixels, offset);

    await provider.didPushRouteInformation(room);
    await tester.pumpAndSettle();
    expect(find.byType(RoomDetailPage), findsOneWidget);
    expect(find.text('Back to Attention'), findsOneWidget);
    await setSize(tester, const Size(1400, 900));
    await tester.pumpAndSettle();
    expect(find.byType(RoomDetailPage), findsOneWidget);
  });

  testWidgets('attention distinguishes no matches from no open items', (tester) async {
    final d = await pumpDashboard(tester);
    await goTo(tester, 'Attention');
    await tester.enterText(find.byType(TextField), 'no such device');
    await settle(tester);
    expect(find.text('No attention items match the filters.'), findsOneWidget);
    await tester.tap(find.text('Clear filters'));
    await settle(tester);
    expect(find.text('3 items in 2 rooms.'), findsOneWidget);
    for (final item in [
      offlineItem('LIB-210'),
      disconnectedItem('SCI-101', 'Projector 1'),
      repeatedItem('SCI-101', 'Projector 1'),
    ]) {
      d.source.send('attention', {'op': 'closed', 'item': item});
    }
    await settle(tester);
    expect(find.text('No open attention items.'), findsOneWidget);
  });

  testWidgets('rooms filter by state and group by building', (tester) async {
    await pumpDashboard(tester);
    await goTo(tester, 'Rooms');
    expect(find.text('SCI (1)'), findsOneWidget);
    expect(find.text('1 room offline. Showing 3.'), findsOneWidget);
    await tester.tap(find.text('All rooms'));
    await tester.pumpAndSettle();
    await tester.tap(find.text('Offline').last);
    await settle(tester);
    expect(find.text('1 room offline. Showing 1.'), findsOneWidget);
    expect(find.text('LIB-210'), findsOneWidget);
    expect(find.text('HOLT_155'), findsNothing);
  });

  testWidgets('updates pause and resume', (tester) async {
    final d = await pumpDashboard(tester);
    await goTo(tester, 'Attention');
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
    final event = find.text('Btn_Volume_Up Pressed · Trace');
    expect(event, findsOneWidget);
    await tester.tap(event);
    await tester.pumpAndSettle();
    expect(find.byType(RoomDetailPage), findsOneWidget);
    expect(find.text('Back to Live feed'), findsOneWidget);
  });

  testWidgets('the live feed shows records from contract 2 rooms', (tester) async {
    final d = await pumpDashboard(tester);
    await goTo(tester, 'Live feed');
    d.source.send(
      'record',
      recordJson(
        'SCI-101',
        'main-display',
        'source',
        'pc',
        label: 'Main Display',
        valueLabel: 'Lectern PC',
      ),
    );
    await settle(tester);
    expect(find.text('Main Display · source: Lectern PC'), findsOneWidget);
    await tester.enterText(find.byType(TextField), 'lectern');
    await settle(tester);
    expect(find.text('Main Display · source: Lectern PC'), findsOneWidget);
  });

  testWidgets('a lost session returns to sign-in with a notice', (tester) async {
    final d = await pumpDashboard(tester);
    await goTo(tester, 'Attention');
    await tester.tap(find.text('Open LIB-210'));
    await tester.pumpAndSettle();
    expect(find.byType(RoomDetailPage), findsOneWidget);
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
      expect(find.text('Overview'), findsOneWidget);
    });
  });
}

/// The browser tab title in effect: the innermost [Title] on screen.
String pageTitle(WidgetTester tester) => tester.widgetList<Title>(find.byType(Title)).last.title;
