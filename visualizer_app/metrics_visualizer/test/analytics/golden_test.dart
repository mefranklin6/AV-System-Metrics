// Golden figures for the demo dataset. The engine reads v1 events and v2
// records through one timeline model; this test proves the v1 path still
// gives exactly the figures it gave before that model existed. Regenerate
// test/fixtures/golden_demo.txt only for an intended change, and explain the
// difference in lib/analytics/README.md:
//
//   AVSM_UPDATE_GOLDEN=1 flutter test test/analytics/golden_test.dart

import 'dart:io';

import 'package:flutter_test/flutter_test.dart';
import 'package:metrics_visualizer/analytics/analytics.dart';
import 'package:metrics_visualizer/data/demo_data.dart';

String _t(DateTime? t) => t == null ? '-' : t.toUtc().toIso8601String();
String _n(num? v) => v == null ? '-' : (v is int ? '$v' : v.toStringAsFixed(6));

/// 64-bit FNV-1a of [text], in hex.
String _fnv(String text) {
  var h = BigInt.parse('cbf29ce484222325', radix: 16);
  final prime = BigInt.parse('100000001b3', radix: 16);
  final mask = (BigInt.one << 64) - BigInt.one;
  for (final unit in text.codeUnits) {
    h = ((h ^ BigInt.from(unit)) * prime) & mask;
  }
  return h.toRadixString(16);
}

/// Every headline figure, one per line, in a stable order.
String goldenSummary(AnalysisResult r) {
  final out = StringBuffer();
  final o = r.overview;
  out.writeln('range ${_t(o.rangeStart)} ${_t(o.rangeEnd)}');
  out.writeln('overview rooms=${o.roomCount} buildings=${o.buildingCount} devices=${o.deviceCount} '
      'events=${o.eventCount} heartbeats=${o.heartbeatCount} sessions=${o.systemSessionCount} '
      'systemHours=${_n(o.totalSystemHours)} daily=${_n(o.averageDailyHoursPerRoom)} '
      'deviceHours=${_n(o.totalDeviceHours)} '
      'inputByTime=${o.mostUsedInputByTime?.key} inputBySelections=${o.mostUsedInputBySelections?.key} '
      'busy=${o.busiestWeekday}/${o.busiestHour}/${_n(o.busiestOccupancy)} busyDay=${o.busiestDayOfWeek}');
  out.writeln('issueCounts ${[for (final s in IssueSeverity.values) '${s.name}=${o.issueCounts[s]}'].join(' ')}');
  for (final s in r.roomSummaries) {
    out.writeln('room ${s.room} building=${s.building} events=${s.eventCount} first=${_t(s.firstEvent)} '
        'last=${_t(s.lastEvent)} sessions=${s.systemSessions} hours=${_n(s.systemHours)} '
        'util=${_n(s.utilization)} afterHours=${_n(s.afterHoursHours)} avg=${_n(s.averageSessionHours)} '
        'reboots=${s.reboots} deviceHours=${_n(s.deviceHours)} devices=${s.deviceIds.join('|')} '
        'topInput=${s.topInput?.key}/${s.topInput?.selections} '
        'issues=${[for (final v in IssueSeverity.values) s.issueCounts[v]].join(',')} '
        'online=${_n(s.onlineFraction)} help=${s.helpEvents} presses=${s.buttonPresses}');
  }
  for (final entry in (r.sessions.entries.toList()..sort((a, b) => a.key.compareTo(b.key)))) {
    final s = entry.value;
    double hours(List<Session> list) => list.fold(0.0, (sum, x) => sum + x.hours);
    out.writeln('sessions ${entry.key} system=${s.system.length}/${_n(hours(s.system))} '
        'devices=${s.devices.length}/${_n(hours(s.devices))} inputs=${s.inputs.length}/${_n(hours(s.inputs))} '
        'mutes=${s.mutes.length}/${_n(hours(s.mutes))} powerOn=${s.powerOnEvents.length} '
        'automatic=${s.automaticInputStarts.length} orphan=${s.orphanStops} duplicate=${s.duplicateStarts}');
    // Every session's times and reasons, as one checksum per room.
    out.writeln('  detail ${_fnv([
      for (final x in s.system) '${_t(x.start)} ${_t(x.end)} ${x.startSource?.name} ${x.offReason.name}',
      for (final x in s.devices) '${x.deviceId} ${_t(x.start)} ${_t(x.end)}',
      for (final x in s.inputs) '${x.inputKey} ${_t(x.start)} ${_t(x.end)}',
      for (final x in s.mutes) '${x.name} ${_t(x.start)} ${_t(x.end)}',
    ].join('\n'))}');
  }
  for (final i in r.issues) {
    out.writeln('issue ${i.type.name} ${i.severity.name} ${i.room} ${i.subject} ${_t(i.start)} ${_t(i.end)} ${i.count}');
  }
  final q = r.dataQuality;
  out.writeln('quality excluded=${q.excludedEvents} admin=${q.adminEvents} unclassified=${q.unclassifiedTotal} '
      'orphan=${q.orphanStops} duplicate=${q.duplicateStarts} unterminated=${q.unterminatedSessions}');
  return out.toString();
}

void main() {
  test('the demo dataset gives the golden figures', () {
    final dataset = generateDemoDataset(end: DateTime.utc(2026, 11, 10));
    // UTC buckets, so hour and weekday figures do not depend on the
    // machine's time zone (CI runs in UTC).
    final summary = goldenSummary(
      analyze(dataset, const AnalysisConfig(useLocalTime: false)),
    );
    final file = File('test/fixtures/golden_demo.txt');
    if (Platform.environment['AVSM_UPDATE_GOLDEN'] == '1') {
      file.writeAsStringSync(summary);
    }
    // A Windows checkout with core.autocrlf gives the file CRLF line endings.
    expect(summary, file.readAsStringSync().replaceAll('\r\n', '\n'));
  });
}
