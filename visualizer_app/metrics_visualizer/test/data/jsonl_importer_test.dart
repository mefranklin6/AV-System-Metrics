import 'dart:convert';
import 'dart:typed_data';

import 'package:flutter_test/flutter_test.dart';
import 'package:metrics_visualizer/data/csv_importer.dart';
import 'package:metrics_visualizer/data/jsonl_importer.dart';
import 'package:metrics_visualizer/data/models.dart';

// Lines as the export command writes them (PostgreSQL json_build_object).
const _export = '''
{"clientname" : "V1_ROOM", "event_timestamp" : "2026-12-16T21:04:48.817778+00:00", "metric" : "Projector_1", "action" : "Started", "event_id" : "b4b9c170-76b2-4fe4-a475-d0624cb76824", "received_at" : "2026-12-16T21:04:49.1+00:00"}
{"clientname" : "V1_ROOM", "hour" : "2026-12-16T21:00:00+00:00", "count" : 2}
{"clientname" : "V2_ROOM", "hour" : "2026-12-16T23:00:00+00:00", "count" : 4}
{"clientname" : "V2_ROOM", "run" : "r1", "first_seen_at" : "2026-12-16T20:04:48.817778+00:00", "last_seen_at" : "2026-12-16T23:04:48.817778+00:00", "started_at" : null, "agent" : null, "subjects" : {"pc": {"id": "pc", "kind": "source", "label": "Lectern PC"}, "main-display": {"id": "main-display", "kind": "output", "main": true, "label": "Main Display"}}}
{"clientname" : "V2_ROOM", "run" : "r1", "seq" : 3, "at" : "2026-12-16T22:04:48.817778+00:00", "received_at" : "2026-12-16T23:04:48.817778+00:00", "type" : "state", "subject" : "main-display", "key" : "level", "value" : 31, "cause" : "user", "label" : "Main Display", "value_label" : null, "db" : -18.5}
{"clientname" : "V2_ROOM", "run" : "r1", "seq" : 2, "at" : "2026-12-16T22:04:48.817778+00:00", "received_at" : "2026-12-16T23:04:48.817778+00:00", "type" : "state", "subject" : "main-display", "key" : "source", "value" : "pc", "cause" : "user", "label" : "Main Display", "value_label" : "Lectern PC", "db" : null}
''';

void main() {
  test('detects JSON Lines by the first character', () {
    expect(looksLikeJsonLines('\n  {"a": 1}'), isTrue);
    expect(looksLikeJsonLines('clientname,event_timestamp'), isFalse);
    expect(looksLikeJsonLines(''), isFalse);
  });

  test('reads v1 events, hourly counts, runs and records from one export', () {
    final ds = importCsvString(_export, sourceName: 'avsm_export.jsonl');
    expect(ds.origin, DatasetOrigin.csv);
    expect(ds.description, 'avsm_export.jsonl');
    expect(ds.clientNames, ['V1_ROOM', 'V2_ROOM']);
    expect(ds.skippedRows, 0);

    final e = ds.events.single;
    expect(e.metric, 'Projector_1');
    expect(e.action, 'Started');
    expect(e.timestamp, DateTime.utc(2026, 12, 16, 21, 4, 48, 817, 778));
    expect(e.eventId, 'b4b9c170-76b2-4fe4-a475-d0624cb76824');

    expect([for (final h in ds.heartbeats) (h.clientName, h.hourStart.hour, h.count)],
        [('V1_ROOM', 21, 2), ('V2_ROOM', 23, 4)]);

    final run = ds.runs.single;
    expect(run.startedAt, isNull);
    expect([for (final s in run.subjects) s.id], ['main-display', 'pc']);
    expect(run.subjects.first.main, isTrue);

    expect(ds.records, hasLength(2));
    final source = ds.records.firstWhere((r) => r.key == 'source');
    expect(source.valueLabel, 'Lectern PC');
    expect(source.cause, 'user');
    expect(ds.records.firstWhere((r) => r.key == 'level').db, -18.5);
    expect(ds.activityCount, 3);

    // Whole UTC hours around everything read.
    expect(ds.rangeStart, DateTime.utc(2026, 12, 16, 21));
    expect(ds.rangeEnd, DateTime.utc(2026, 12, 17));
  });

  test('UTF-16 files from PowerShell 5 are read too', () {
    final units = [0xFEFF, ..._export.codeUnits];
    final bytes = Uint8List(units.length * 2);
    for (var i = 0; i < units.length; i++) {
      bytes[2 * i] = units[i] & 0xFF;
      bytes[2 * i + 1] = units[i] >> 8;
    }
    expect(importCsvBytes(bytes, sourceName: 'x').records, hasLength(2));
    expect(importCsvBytes(Uint8List.fromList(utf8.encode(_export)), sourceName: 'x').events, hasLength(1));
  });

  test('heartbeat events and counts for the same hour are added; manifests are skipped', () {
    final ds = importJsonLinesString('''
{"clientname": "A", "event_timestamp": "2026-12-16T10:05:00Z", "metric": "Ok", "action": "Heartbeat"}
{"clientname": "A", "event_timestamp": "2026-12-16T10:35:00Z", "metric": "Ok", "action": "Heartbeat"}
{"clientname": "A", "hour": "2026-12-16T10:00:00Z", "count": 3}
{"clientname": "A", "run": "r", "seq": 1, "at": "2026-12-16T10:00:00Z", "type": "manifest"}
''', sourceName: 'x');
    expect(ds.events, isEmpty);
    expect(ds.records, isEmpty);
    expect(ds.heartbeats.single.count, 5);
    expect(ds.skippedRows, 0);
  });

  test('runs may list their subjects as the API does', () {
    final ds = importJsonLinesString('''
{"clientname": "A", "run": "r", "first_seen_at": "2026-12-16T10:00:00Z", "last_seen_at": "2026-12-16T11:00:00Z", "agent": "avsm-gcp/0.4.0", "subjects": [{"id": "projector", "kind": "device", "label": "Projector", "type": "projector"}]}
{"clientname": "A", "run": "r", "seq": 2, "at": "2026-12-16T10:01:00Z", "type": "state", "subject": "projector", "key": "power", "value": "on", "record": {"seq": 2}}
''', sourceName: 'x');
    expect(ds.runs.single.agent, 'avsm-gcp/0.4.0');
    expect(ds.runs.single.subjects.single.extra, {'type': 'projector'});
    expect(ds.records.single.value, 'on');
  });

  test('unreadable lines are skipped and counted', () {
    final ds = importJsonLinesString('''
{"clientname": "A", "event_timestamp": "2026-12-16T10:05:00Z", "metric": "Projector", "action": "Started"}
not json
[1, 2]
{"clientname": "A", "event_timestamp": "2026-12-16 10:05:00", "metric": "Projector", "action": "Stopped"}
{"clientname": "A", "run": "r", "seq": "two", "at": "2026-12-16T10:00:00Z", "type": "state"}
{"clientname": "A", "something": "else"}
{"metric": "Projector", "action": "Started", "event_timestamp": "2026-12-16T10:05:00Z"}
''', sourceName: 'x');
    expect(ds.events, hasLength(1));
    expect(ds.skippedRows, 6);
  });

  test('a file with nothing usable is an error that says what to do', () {
    expect(
        () => importJsonLinesString('{"a": 1}\n{"b": 2}\n', sourceName: 'x'),
        throwsA(isA<CsvImportException>()
            .having((e) => e.message, 'message', 'None of the 2 lines could be read.')
            .having((e) => e.suggestion, 'suggestion', contains('export command'))));
    expect(
        () => importJsonLinesString(
            '{"clientname": "A", "run": "r", "first_seen_at": "2026-12-16T10:00:00Z", "last_seen_at": "2026-12-16T11:00:00Z", "subjects": {}}\n',
            sourceName: 'x'),
        throwsA(isA<CsvImportException>()));
  });

  test('the export command writes every field the importer reads', () {
    for (final field in [
      'event_timestamp', 'metric', 'action', 'event_id', 'received_at', // v1
      'hour', 'count', // online counts
      'first_seen_at', 'last_seen_at', 'started_at', 'agent', 'subjects', // runs
      'seq', 'at', 'type', 'subject', 'key', 'value', 'cause', 'label', 'value_label', 'db', // records
    ]) {
      expect(recommendedExportCommand, contains("'$field'"), reason: field);
    }
    expect(recommendedExportCommand, isNot(contains('source_ip')));
    expect(recommendedExportCommand, endsWith('> avsm_export.jsonl'));
  });
}
