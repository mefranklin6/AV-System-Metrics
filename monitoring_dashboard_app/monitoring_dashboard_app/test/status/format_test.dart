import 'package:avsm_client/avsm_client.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:monitoring_dashboard_app/status/format.dart';
import 'package:monitoring_dashboard_app/status/view.dart';

import '../helpers.dart';

AttentionItem item(Map<String, Object?> j) => AttentionItem.fromJson(JsonReader(j));

void main() {
  test('periods use the two largest units', () {
    expect(formatPeriod(const Duration(seconds: 1)), '1 second');
    expect(formatPeriod(const Duration(seconds: 45)), '45 seconds');
    expect(formatPeriod(const Duration(minutes: 12, seconds: 30)), '12 minutes');
    expect(formatPeriod(const Duration(hours: 1, minutes: 5)), '1 hour 5 minutes');
    expect(formatPeriod(const Duration(days: 2, hours: 4, minutes: 9)), '2 days 4 hours');
    expect(formatPeriod(const Duration(hours: -1)), '0 seconds');
  });

  test('times are local and relative to now', () {
    final t = TimeText(now);
    expect(t.clock(now.subtract(const Duration(minutes: 30)).toUtc()), '1:30 PM');
    expect(t.clock(DateTime(2026, 11, 9, 9, 5).toUtc()), 'Mon 9:05 AM');
    expect(t.clock(DateTime(2026, 10, 1, 9, 5).toUtc()), 'Oct 1, 9:05 AM');
    expect(t.clock(DateTime(2025, 10, 1, 9, 5).toUtc()), 'Oct 1, 2025, 9:05 AM');
    expect(TimeText(now, use24Hour: true).clock(now.toUtc()), '14:00');
    expect(t.ago(now.subtract(const Duration(seconds: 20))), 'less than a minute ago');
    expect(t.since(now.subtract(const Duration(minutes: 12))), 'since 1:48 PM (12 minutes)');
  });

  test('facts for each kind', () {
    final t = TimeText(now);
    expect(attentionFacts(item(offlineItem('LIB-210')), t), [
      'Last report: 1:53 PM (7 minutes ago)',
      'Reports every 1 minute',
      'Shown as offline after 3 minutes without a report',
      'Listed since 1:56 PM (4 minutes)',
    ]);
    expect(
      attentionFacts(item(disconnectedItem('SCI-101', 'Projector 1')), t).first,
      'Disconnected since 1:48 PM (12 minutes)',
    );
    expect(attentionFacts(item(repeatedItem('SCI-101', 'Projector 1')), t).take(2), [
      '6 changes in the last 30 minutes',
      'Latest: Disconnected at 1:57 PM (3 minutes ago)',
    ]);
    expect(
      attentionFacts(item(repeatedlyOfflineItem('SCI-101')), t).first,
      'Offline and back 3 times in the last 2 hours',
    );
  });

  test('buildings come from the start of the room name', () {
    expect(buildingOf('SCI-101'), 'SCI');
    expect(buildingOf('Holt_155'), 'HOLT');
    expect(buildingOf('ARTS 2'), 'ARTS');
    expect(buildingOf('MERIAM'), 'Other');
    expect(buildingOf('101'), 'Other');
  });

  test('wording states facts only', () {
    // The same list the server's TestAttentionWording uses.
    const forbidden = [
      'replace',
      'repair',
      'fix',
      'fail',
      'bad',
      'critical',
      'severe',
      'urgent',
      'broken',
      'fault',
      'error',
      'problem',
      'issue',
      'cable',
      'should',
      'must',
      'need',
      'recommend',
      'please',
      'check',
      'ticket',
      'help desk',
      'helpdesk',
      'training',
      'user',
      'unplug',
      'reboot',
      'restart',
      'power cycle',
      'likely',
      'probably',
    ];
    final t = TimeText(now);
    final texts = <String>[
      for (final j in [
        offlineItem('A'),
        disconnectedItem('A', 'Projector 1'),
        repeatedItem('A', 'Projector 1'),
        repeatedlyOfflineItem('A'),
      ])
        ...attentionFacts(item(j), t),
      for (final k in AttentionKind.order) kindLabel(k),
      for (final p in ['online', 'offline', 'no_heartbeats']) presenceLabel(p),
      for (final s in ['declared', 'observed', 'assumed']) intervalText(60, s),
      stateText(null, t),
      stateText(StateValue(state: 'Disconnected', since: now.toUtc(), source: 'snapshot'), t),
      (ChangeSummary()
            ..wentOffline = 2
            ..backOnline = 1
            ..opened = 1
            ..closed = 3)
          .describe(),
    ];
    for (final text in texts) {
      for (final word in forbidden) {
        expect(text.toLowerCase().contains(word), isFalse, reason: '"$text" uses "$word"');
      }
    }
  });
}
