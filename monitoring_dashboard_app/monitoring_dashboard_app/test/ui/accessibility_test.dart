// Every screen at phone and desktop widths, at 100% and 200% text: no
// overflow (a failing test), readable contrast, and labelled, large enough
// tap targets (WCAG 1.4.3, 1.4.4, 1.4.10, 2.5.8, 4.1.2), in every theme.

import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';

import 'package:monitoring_dashboard_app/ui/widgets/common.dart';

import 'ui_helpers.dart';

void main() {
  for (final size in const [Size(320, 640), Size(1280, 900)]) {
    for (final scale in const [1.0, 2.0]) {
      final name = '${size.width.toInt()} wide, text ${scale}x';

      testWidgets('signed-in screens: $name', (tester) async {
        final semantics = tester.ensureSemantics();
        await pumpDashboard(tester, size: size, textScale: scale);
        await expectAccessible(tester);
        for (final tab in ['Rooms', 'Live feed', 'Settings', 'Attention']) {
          await tester.tap(find.text(tab).last);
          await settle(tester);
          await expectAccessible(tester);
        }
        await reveal(tester, find.text('Open LIB-210'));
        await tester.tap(find.text('Open LIB-210'));
        // On phones the room opens as a page; check it once it has faded in.
        await tester.pumpAndSettle();
        await expectAccessible(tester);
        semantics.dispose();
      });

      testWidgets('sign-in: $name', (tester) async {
        final semantics = tester.ensureSemantics();
        await pumpDashboard(tester, size: size, textScale: scale, signedIn: false, web: false);
        await expectAccessible(tester);
        semantics.dispose();
      });
    }
  }

  // Contrast in the other themes, on every tab and the room page.
  for (final (name, prefs) in const [
    ('dark', {'theme_mode': 'dark'}),
    ('light high contrast', {'theme_mode': 'light', 'high_contrast': true}),
    ('dark high contrast', {'theme_mode': 'dark', 'high_contrast': true}),
  ]) {
    testWidgets('theme: $name', (tester) async {
      final semantics = tester.ensureSemantics();
      await pumpDashboard(tester, size: const Size(1280, 900), preferences: prefs);
      await expectAccessible(tester);
      for (final tab in ['Rooms', 'Live feed', 'Settings', 'Attention']) {
        await tester.tap(find.text(tab).last);
        await settle(tester);
        await expectAccessible(tester);
      }
      await tester.tap(find.text('Open LIB-210'));
      await settle(tester);
      await expectAccessible(tester);
      semantics.dispose();
    });
  }

  testWidgets('every heading is its own heading node named by its text', (tester) async {
    final semantics = tester.ensureSemantics();
    await pumpDashboard(tester, size: const Size(1400, 900));
    Future<void> check(String where) async {
      final headings = tester.widgetList<Heading>(find.byType(Heading)).toList();
      expect(headings, isNotEmpty, reason: where);
      for (final h in headings) {
        final data = tester.getSemantics(find.byWidget(h)).getSemanticsData();
        expect(data.label, h.text, reason: '$where: ${h.text}');
        expect(data.flagsCollection.isHeader, isTrue, reason: '$where: ${h.text}');
      }
    }

    await check('Attention');
    await tester.tap(find.text('Open LIB-210'));
    await settle(tester);
    await check('Attention with room');
    for (final tab in ['Rooms', 'Live feed', 'Settings']) {
      await tester.tap(find.text(tab).last);
      await settle(tester);
      await check(tab);
    }
    semantics.dispose();
  });

  testWidgets('the text size slider is named with its value', (tester) async {
    final semantics = tester.ensureSemantics();
    await pumpDashboard(tester);
    await tester.tap(find.text('Settings').last);
    await settle(tester);
    final data = tester.getSemantics(find.byType(Slider)).getSemanticsData();
    expect(data.value, '100 percent');
    expect(data.label, 'Text size');
    expect(data.flagsCollection.isSlider, isTrue);
    semantics.dispose();
  });
}
