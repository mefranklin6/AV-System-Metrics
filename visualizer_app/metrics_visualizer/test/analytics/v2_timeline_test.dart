// Contract v2 records in the analytics engine. The Implementation Guide's
// example session, sent as v1 events (guide_example_test.dart) and as v2
// records, must give the same figures.

import 'package:flutter_test/flutter_test.dart';
import 'package:metrics_visualizer/analytics/analytics.dart';
import 'package:metrics_visualizer/analytics/v2_timeline.dart';

import 'helpers.dart';

const _run = '6f1c2d3e-4b5a-4c6d-8e7f-0a1b2c3d4e5f';

DateTime _at(int h, int m, int s) => DateTime.utc(2026, 1, 5, h, m, s);

V2Run _runOf(String room) => V2Run(
      clientName: room,
      run: _run,
      firstSeenAt: _at(8, 0, 0),
      lastSeenAt: _at(16, 0, 0),
      startedAt: _at(8, 0, 0),
      agent: 'test/1',
      subjects: const [
        V2Subject(id: 'main-display', kind: 'output', label: 'Main Display', main: true, extra: {'device': 'projector-1'}),
        V2Subject(id: 'side-display', kind: 'output', label: 'Side Display', main: false, extra: {}),
        V2Subject(id: 'pc', kind: 'source', label: 'Lectern PC', main: false, extra: {}),
        V2Subject(id: 'hdmi-1', kind: 'source', label: 'HDMI 1', main: false, extra: {'type': 'hdmi'}),
        V2Subject(id: 'projector-1', kind: 'device', label: 'Projector 1', main: false, extra: {'type': 'projector'}),
        V2Subject(id: 'program-audio', kind: 'audio', label: 'Program Audio', main: false, extra: {}),
        V2Subject(id: 'help', kind: 'control', label: 'Help', main: false, extra: {'role': 'help'}),
      ],
    );

/// The guide's session as a v2 program reports it.
List<V2Record> _session(String room, {String run = _run, int seqFrom = 1}) {
  var seq = seqFrom;
  const labels = {
    'room': null,
    'main-display': 'Main Display',
    'side-display': 'Side Display',
    'projector-1': 'Projector 1',
    'program-audio': 'Program Audio',
    'help': 'Help',
  };
  V2Record rec(DateTime at, String type, String subject, String key, Object? value,
          {String? cause, String? valueLabel, double? db}) =>
      V2Record(
        clientName: room,
        run: run,
        seq: seq++,
        at: at,
        type: type,
        subject: subject,
        label: labels[subject],
        key: key,
        value: value,
        valueLabel: valueLabel,
        cause: cause,
        db: db,
      );
  return [
    rec(_at(8, 0, 0), 'state', 'room', 'power', 'off'),
    rec(_at(8, 0, 0), 'state', 'projector-1', 'comms', 'online'),
    rec(_at(13, 58, 2), 'state', 'room', 'power', 'warming', cause: 'user'),
    rec(_at(13, 58, 3), 'state', 'main-display', 'source', 'pc', cause: 'program', valueLabel: 'Lectern PC'),
    rec(_at(13, 58, 4), 'state', 'projector-1', 'power', 'warming', cause: 'program'),
    rec(_at(13, 58, 40), 'state', 'room', 'power', 'on'),
    rec(_at(14, 3, 11), 'state', 'main-display', 'source', 'hdmi-1', cause: 'user', valueLabel: 'HDMI 1'),
    rec(_at(14, 5, 0), 'state', 'side-display', 'source', 'pc', cause: 'user', valueLabel: 'Lectern PC'),
    rec(_at(14, 20, 45), 'state', 'program-audio', 'mute', true, cause: 'user'),
    rec(_at(14, 21, 30), 'state', 'program-audio', 'mute', false, cause: 'user'),
    rec(_at(14, 30, 12), 'event', 'help', 'pressed', null),
    rec(_at(14, 55, 0), 'state', 'program-audio', 'level', 40, cause: 'user', db: -20),
    rec(_at(15, 0, 0), 'state', 'main-display', 'x-aspect', 'wide'),
    rec(_at(15, 15, 9), 'state', 'room', 'power', 'cooling', cause: 'user'),
    rec(_at(15, 15, 10), 'state', 'projector-1', 'power', 'cooling', cause: 'program'),
    rec(_at(15, 15, 50), 'state', 'room', 'power', 'off'),
  ];
}

/// The same session as v1 events, from guide_example_test.dart.
List<MetricEvent> _v1Session(String room) => [
      ev(room, _at(8, 0, 0), 'Program Start', 'Started'),
      ev(room, _at(13, 58, 2), 'System Power - User', 'Started'),
      ev(room, _at(13, 58, 3), 'Source - Lectern PC', 'Started'),
      ev(room, _at(13, 58, 4), 'Projector 1', 'Started'),
      ev(room, _at(13, 58, 40), 'System Startup Complete', 'Trace'),
      ev(room, _at(14, 3, 11), 'Source - HDMI 1', 'Started'),
      ev(room, _at(14, 20, 45), 'Program Audio Mute', 'Started'),
      ev(room, _at(14, 21, 30), 'Program Audio Mute', 'Stopped'),
      ev(room, _at(14, 30, 12), 'Help Pressed', 'Trace'),
      ev(room, _at(14, 55, 0), 'Program Audio Volume', 'Level 40'),
      ev(room, _at(15, 15, 9), 'System Power - User', 'Stopped'),
      ev(room, _at(15, 15, 10), 'Projector 1', 'Stopped'),
      ev(room, _at(15, 15, 50), 'System Shutdown Complete', 'Trace'),
    ];

Dataset _dataset({List<MetricEvent> events = const [], List<V2Record> records = const [], List<V2Run> runs = const []}) =>
    Dataset(
      events: events,
      records: records,
      runs: runs,
      heartbeats: const [],
      rangeStart: DateTime.utc(2026, 1, 5),
      rangeEnd: DateTime.utc(2026, 1, 6),
      origin: DatasetOrigin.demo,
      description: 'test',
    );

int _minutes(Duration d) => (d.inSeconds / 60).round();

/// The figures the guide example checks, in a form two analyses can be
/// compared by.
Map<String, Object?> _figures(AnalysisResult r, String room) {
  final s = r.sessions[room]!;
  final d = r.devices.devices.single;
  final mute = r.audio.mutes.single;
  return {
    'unclassified': r.dataQuality.unclassifiedTotal,
    'system': [for (final x in s.system) (_minutes(x.duration), x.startSource, x.offReason)],
    'automatic': s.automaticInputStarts.length,
    'inputs': [for (final i in s.inputs) (i.inputLabel, _minutes(i.duration), i.endKind)],
    'selections': r.inputs.totalSelections,
    'device': (d.deviceId, d.deviceType, (d.onHours * 60).round()),
    'mute': (mute.name, mute.muteCount, (mute.mutedHours * 3600).round()),
    'volume': r.audio.volumes.single.averageLevel,
    'help': r.roomSummary(room)!.helpEvents,
    'reboots': r.roomSummary(room)!.reboots,
    'issues': {for (final i in r.issues) i.type},
    'helpIssueStart': r.issues.singleWhere((i) => i.type == IssueType.helpEvents).start,
  };
}

void main() {
  const room = 'SCI-101';

  test('the guide example gives the same figures from v1 events and v2 records', () {
    final v1 = analyze(_dataset(events: _v1Session(room)), utcConfig);
    final v2 = analyze(_dataset(records: _session(room), runs: [_runOf(room)]), utcConfig);
    final expected = _figures(v1, room);
    expect(_figures(v2, room), expected);
    // The guide's own numbers, so a change to both paths still fails.
    expect(expected['system'], [(77, PowerSource.user, OffReason.user)]);
    expect(expected['inputs'], [('Lectern PC', 5, SessionEnd.switched), ('HDMI 1', 72, SessionEnd.systemOff)]);
    expect(expected['device'], ('Projector 1', 'PROJECTOR', 77));
    // v2 also reports the projector's connection. The run start, the side
    // display and the extension are not counted as events.
    expect(v2.roomSummary(room)!.eventCount, v1.roomSummary(room)!.eventCount + 1);
  });

  test('one dataset mixes v1 and v2 rooms', () {
    final r = analyze(
        _dataset(events: _v1Session('V1-ROOM'), records: _session('V2-ROOM'), runs: [_runOf('V2-ROOM')]), utcConfig);
    expect(r.rooms, ['V1-ROOM', 'V2-ROOM']);
    List<Object> system(String room) =>
        [for (final x in r.sessions[room]!.system) (_minutes(x.duration), x.startSource, x.offReason)];
    expect(system('V2-ROOM'), system('V1-ROOM'));
    expect(r.inputs.totalSelections, 2);
    expect(r.devices.devices, hasLength(2));
  });

  group('mapping', () {
    final classifier = MetricClassifier(const ClassifierConfig());
    List<ClassifiedEvent> map(List<V2Record> records, [List<V2Run>? runs]) =>
        classifyV2Room(records, runs ?? [_runOf(room)], classifier);

    test('a run starts with a program start at its start time', () {
      final t = map(_session(room));
      expect(t.first.event, isA<V2RunStart>());
      expect(t.first.meaning.lifecycle, LifecycleKind.programStart);
      expect(t.first.time, _at(8, 0, 0));
      expect(t.where((e) => e.meaning.lifecycle == LifecycleKind.programStart), hasLength(1));
    });

    test('room power: warming starts, on completes start-up, cooling stops, off completes shut-down', () {
      final t = map(_session(room));
      final power = [
        for (final e in t)
          if (e.meaning.category == EventCategory.systemPower) (e.meaning.phase, e.meaning.powerSource, e.meaning.powerReason)
          else if (e.meaning.category == EventCategory.lifecycle) (e.meaning.lifecycle, null, null),
      ];
      expect(power, [
        (LifecycleKind.programStart, null, null),
        (EventPhase.started, PowerSource.user, 'User'),
        (LifecycleKind.startupComplete, null, null),
        (EventPhase.stopped, PowerSource.user, 'User'),
        (LifecycleKind.shutdownComplete, null, null),
      ]);
    });

    test('only the main output selects sources; the reported cause decides automatic', () {
      final inputs = [
        for (final e in map(_session(room)))
          if (e.meaning.category == EventCategory.input) (e.meaning.inputLabel, e.meaning.automatic),
      ];
      expect(inputs, [('Lectern PC', true), ('HDMI 1', false)]);
    });

    test('none ends the source on screen', () {
      final t = map([
        ..._session(room).take(4),
        V2Record(clientName: room, run: _run, seq: 99, at: _at(14, 0, 0), type: 'state', subject: 'main-display',
            label: 'Main Display', key: 'source', value: 'none', cause: 'user'),
      ]);
      final last = t.last.meaning;
      expect((last.category, last.phase, last.inputLabel), (EventCategory.input, EventPhase.stopped, 'Lectern PC'));
    });

    test('a repeated state is not a new start, and a new run resets state', () {
      final records = _session(room).take(3).toList(); // off, comms, warming
      final again = V2Record(clientName: room, run: _run, seq: 50, at: _at(14, 0, 0), type: 'state',
          subject: 'room', key: 'power', value: 'on');
      const next = 'a0a0a0a0-0000-4000-8000-000000000000';
      final nextRun = V2Record(clientName: room, run: next, seq: 1, at: _at(15, 0, 0), type: 'state',
          subject: 'room', key: 'power', value: 'on', cause: 'restore');
      final t = map([...records, again, nextRun]);
      final starts = [
        for (final e in t)
          if (e.meaning.category == EventCategory.systemPower) e.meaning.powerSource
      ];
      expect(starts, [PowerSource.user, PowerSource.restore]);
      expect(t.where((e) => e.meaning.lifecycle == LifecycleKind.programStart), hasLength(2));
      expect(t.where((e) => e.meaning.lifecycle == LifecycleKind.startupComplete), hasLength(1));
    });

    test('a record of an earlier run after a later run started is ignored', () {
      const next = 'a0a0a0a0-0000-4000-8000-000000000000';
      final t = map([
        V2Record(clientName: room, run: _run, seq: 1, at: _at(9, 0, 0), type: 'state', subject: 'room', key: 'power', value: 'on'),
        V2Record(clientName: room, run: next, seq: 1, at: _at(9, 1, 0), type: 'state', subject: 'room', key: 'power', value: 'off'),
        V2Record(clientName: room, run: _run, seq: 2, at: _at(9, 2, 0), type: 'state', subject: 'room', key: 'power', value: 'off'),
      ]);
      expect([for (final e in t) e.event.detail], ['started', 'power: on', 'started']);
    });

    test('device type comes from the manifest, else from the label', () {
      final noType = V2Run(clientName: room, run: _run, firstSeenAt: _at(8, 0, 0), lastSeenAt: _at(9, 0, 0),
          subjects: const [V2Subject(id: 'display-2', kind: 'device', label: 'Display 2', main: false, extra: {})]);
      final t = map([
        V2Record(clientName: room, run: _run, seq: 1, at: _at(8, 0, 0), type: 'state', subject: 'display-2',
            label: 'Display 2', key: 'power', value: 'on'),
      ], [noType]);
      final m = t.last.meaning;
      expect((m.category, m.deviceId, m.deviceType, m.deviceNumber), (EventCategory.device, 'Display 2', 'DISPLAY', 2));
      final withType = map(_session(room)).firstWhere((e) => e.meaning.category == EventCategory.device).meaning;
      expect(withType.deviceType, 'PROJECTOR');
    });

    test('a control role decides help; without one the Event recognition patterns apply', () {
      final run = V2Run(clientName: room, run: _run, firstSeenAt: _at(8, 0, 0), lastSeenAt: _at(9, 0, 0), subjects: const [
        V2Subject(id: 'tech', kind: 'control', label: 'Tech Support', main: false, extra: {'role': 'help'}),
        V2Subject(id: 'help-desk', kind: 'control', label: 'Help Desk Info', main: false, extra: {'role': 'navigation'}),
        V2Subject(id: 'help', kind: 'control', label: 'Help', main: false, extra: {}),
      ]);
      V2Record press(String id, String label, int seq) => V2Record(clientName: room, run: _run, seq: seq,
          at: _at(8, 0, seq), type: 'event', subject: id, label: label, key: 'pressed');
      final t = map([press('tech', 'Tech Support', 1), press('help-desk', 'Help Desk Info', 2), press('help', 'Help', 3)], [run]);
      final controls = [for (final e in t.skip(1)) (e.meaning.category, e.meaning.isNavigation)];
      expect(controls, [
        (EventCategory.help, false),
        (EventCategory.uiTrace, true),
        (EventCategory.help, false),
      ]);
    });

    test('pages, occupancy, faults, measures and extensions are not analysed', () {
      V2Record r(String type, String subject, String key, Object? value) => V2Record(
          clientName: room, run: _run, seq: 1, at: _at(8, 0, 0), type: type, subject: subject, key: key, value: value);
      final t = map([
        r('state', 'touch-panel', 'page', 'home'),
        r('state', 'room', 'occupancy', true),
        r('state', 'projector-1', 'fault', 'lamp'),
        r('measure', 'projector-1', 'lamp_hours', 1200),
        r('state', 'main-display', 'x-aspect', 'wide'),
      ]);
      expect(t, hasLength(1)); // the run start
    });
  });

  test('roomTimeline merges a room\'s v1 events and v2 records in time order', () {
    final early = [ev(room, _at(7, 0, 0), 'Program Start', 'Started'), ev(room, _at(7, 30, 0), 'Ok', 'Heartbeat')];
    final t = roomTimeline(
        _dataset(events: early, records: _session(room), runs: [_runOf(room)]), room, const ClassifierConfig());
    expect(t.first.event, isA<MetricEvent>());
    expect(t[1].event, isA<V2RunStart>());
    expect(t.where((e) => e.meaning.category == EventCategory.heartbeat), isEmpty);
    for (var i = 1; i < t.length; i++) {
      expect(t[i].time.isBefore(t[i - 1].time), isFalse);
    }
    expect(roomTimeline(_dataset(events: early), 'other', const ClassifierConfig()), isEmpty);
  });
}
