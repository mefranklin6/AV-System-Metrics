// Imports the JSON Lines export of a self-hosted server ([recommendedExportCommand])
// into a [Dataset]: v1 events from `metric_events`, contract v2 runs and
// records, and hourly online counts. Pure Dart, like the CSV importer, so it
// runs in the same background isolate.
//
// Every line is one JSON object. Its keys say what it is:
//
// * `subjects`: a v2 program run with its manifest (`v2_runs`); `subjects`
//   is the stored map of subject id to subject, or a list of subjects as
//   `GET /api/v1/runs` returns it.
// * `hour` and `count`: how often the room made contact in that UTC hour:
//   v1 heartbeats or v2 accepted batches. Counts for the same room and hour
//   are added.
// * `type` and `run`: a v2 record, in the shape of a `GET /api/v1/records`
//   item. Manifest records are skipped (the run line carries the manifest).
// * `metric` and `action`: a v1 event, in the columns of the CSV export. A
//   `Heartbeat` counts toward its hour, as in the CSV importer.
//
// Lines that are not JSON objects, or lack a required field, are counted as
// skipped rows.

import 'dart:convert';

import 'csv_importer.dart' show CsvImportException;
import 'models.dart';

/// Whether [text] looks like a JSON Lines export: its first non-blank
/// character opens a JSON object.
bool looksLikeJsonLines(String text) {
  for (var i = 0; i < text.length; i++) {
    final c = text.codeUnitAt(i);
    if (c == 0x20 || c == 0x09 || c == 0x0A || c == 0x0D) continue;
    return c == 0x7B; // {
  }
  return false;
}

/// Parses JSON Lines export text. Throws [CsvImportException] when nothing
/// in it can be used.
Dataset importJsonLinesString(String text, {required String sourceName}) =>
    _JsonLinesImporter(text, sourceName).run();

class _JsonLinesImporter {
  _JsonLinesImporter(this.text, this.sourceName);

  final String text;
  final String sourceName;

  final Map<String, String> _intern = {};
  final List<MetricEvent> _events = [];
  final List<V2Record> _records = [];
  final List<V2Run> _runs = [];
  // client -> (hour index since epoch -> count)
  final Map<String, Map<int, int>> _hours = {};
  int _skipped = 0;
  int? _minMicros;
  int? _maxMicros;

  static const int _microsPerHour = Duration.microsecondsPerHour;

  String _i(String s) => _intern.putIfAbsent(s, () => s);

  Dataset run() {
    for (final line in const LineSplitter().convert(text)) {
      if (line.trim().isEmpty) continue;
      Object? decoded;
      try {
        decoded = jsonDecode(line);
      } on FormatException {
        _skipped++;
        continue;
      }
      if (decoded is! Map<String, Object?> || !_add(decoded)) _skipped++;
    }

    if (_minMicros == null) {
      if (_skipped > 0) {
        throw CsvImportException('None of the $_skipped lines could be read.',
            suggestion: 'Check that the file was made with the export command shown on the Data source page '
                'and was not changed afterwards.');
      }
      throw const CsvImportException('The export has no events, records or online counts.',
          suggestion: 'Widen the date range of the export and try again.');
    }

    final heartbeats = <HeartbeatBucket>[];
    for (final client in _hours.keys.toList()..sort()) {
      final hours = _hours[client]!;
      for (final k in hours.keys.toList()..sort()) {
        heartbeats.add(HeartbeatBucket(
          clientName: client,
          hourStart: DateTime.fromMicrosecondsSinceEpoch(k * _microsPerHour, isUtc: true),
          count: hours[k]!,
        ));
      }
    }
    // Whole UTC hours, as in the CSV importer, so hourly counts fall inside.
    final startHour = _floorDiv(_minMicros!, _microsPerHour);
    final endHour = _floorDiv(_maxMicros!, _microsPerHour) + 1;
    return Dataset(
      events: _events,
      records: _records,
      runs: _runs,
      heartbeats: heartbeats,
      rangeStart: DateTime.fromMicrosecondsSinceEpoch(startHour * _microsPerHour, isUtc: true),
      rangeEnd: DateTime.fromMicrosecondsSinceEpoch(endHour * _microsPerHour, isUtc: true),
      origin: DatasetOrigin.csv,
      description: sourceName,
      skippedRows: _skipped,
    );
  }

  /// Adds one line; false when it cannot be used.
  bool _add(Map<String, Object?> j) {
    final client = _text(j['clientname']);
    if (client == null) return false;
    if (j.containsKey('subjects')) return _addRun(client, j);
    if (j.containsKey('hour')) {
      final hour = _time(j['hour']);
      final count = j['count'];
      if (hour == null || count is! int || count <= 0) return false;
      _addHour(client, hour, count);
      return true;
    }
    if (j.containsKey('type') && j.containsKey('run')) return _addRecord(client, j);
    if (j.containsKey('metric') && j.containsKey('action')) return _addEvent(client, j);
    return false;
  }

  bool _addRun(String client, Map<String, Object?> j) {
    final run = _text(j['run']);
    final first = _time(j['first_seen_at']);
    final last = _time(j['last_seen_at']);
    final raw = j['subjects'];
    final list = switch (raw) {
      final Map<String, Object?> m => m.values.toList(),
      final List<Object?> l => l,
      _ => null,
    };
    if (run == null || first == null || last == null || list == null) return false;
    final subjects = <V2Subject>[];
    for (final s in list) {
      if (s is! Map<String, Object?>) return false;
      final id = _text(s['id']), kind = _text(s['kind']), label = _text(s['label']);
      if (id == null || kind == null || label == null) return false;
      subjects.add(V2Subject(
        id: id,
        kind: kind,
        label: label,
        main: s['main'] == true,
        extra: {
          for (final e in s.entries)
            if (!const {'id', 'kind', 'label', 'main'}.contains(e.key)) e.key: e.value,
        },
      ));
    }
    subjects.sort((a, b) => a.id.compareTo(b.id));
    _runs.add(V2Run(
      clientName: _i(client),
      run: run,
      firstSeenAt: first,
      lastSeenAt: last,
      startedAt: _time(j['started_at']),
      agent: _text(j['agent']),
      subjects: subjects,
    ));
    // A run widens the range only through its records, like the API's range.
    return true;
  }

  bool _addRecord(String client, Map<String, Object?> j) {
    final type = _text(j['type']);
    if (type == 'manifest') return true;
    final run = _text(j['run']);
    final seq = j['seq'];
    final at = _time(j['at']);
    if (type == null || run == null || seq is! int || at == null) return false;
    _seen(at);
    final db = j['db'] ?? switch (j['record']) {
      {'db': final Object? db} => db,
      _ => null,
    };
    _records.add(V2Record(
      clientName: _i(client),
      run: _i(run),
      seq: seq,
      at: at,
      type: _i(type),
      subject: _internOrNull(_text(j['subject'])),
      label: _internOrNull(_text(j['label'])),
      key: _internOrNull(_text(j['key'])),
      value: j['value'],
      valueLabel: _internOrNull(_text(j['value_label'])),
      cause: _internOrNull(_text(j['cause'])),
      db: db is num ? db.toDouble() : null,
      receivedAt: _time(j['received_at']),
    ));
    return true;
  }

  bool _addEvent(String client, Map<String, Object?> j) {
    final metric = j['metric'], action = _text(j['action']);
    final ts = _time(j['event_timestamp'] ?? j['timestamp']);
    if (metric is! String || action == null || ts == null) return false;
    if (action.toLowerCase() == 'heartbeat') {
      _addHour(client, ts, 1);
      return true;
    }
    _seen(ts);
    _events.add(MetricEvent(
      clientName: _i(client),
      timestamp: ts,
      metric: _i(metric.trim()),
      action: _i(action),
      eventId: _text(j['event_id']),
      receivedAt: _time(j['received_at']),
    ));
    return true;
  }

  void _addHour(String client, DateTime at, int count) {
    final micros = at.microsecondsSinceEpoch;
    _seen(at);
    final hours = _hours.putIfAbsent(_i(client), () => <int, int>{});
    final key = _floorDiv(micros, _microsPerHour);
    hours[key] = (hours[key] ?? 0) + count;
  }

  void _seen(DateTime t) {
    final micros = t.microsecondsSinceEpoch;
    if (_minMicros == null || micros < _minMicros!) _minMicros = micros;
    if (_maxMicros == null || micros > _maxMicros!) _maxMicros = micros;
  }

  String? _internOrNull(String? s) => s == null ? null : _i(s);

  static String? _text(Object? v) {
    if (v is! String) return null;
    final t = v.trim();
    return t.isEmpty ? null : t;
  }

  /// RFC 3339 times as PostgreSQL's JSON functions and the API write them.
  /// A time without a zone is not trusted, since its zone is unknown.
  static DateTime? _time(Object? v) {
    if (v is! String) return null;
    final s = v.trim();
    if (!RegExp(r'(Z|[+-]\d\d(:?\d\d)?)$', caseSensitive: false).hasMatch(s)) return null;
    return DateTime.tryParse(s)?.toUtc();
  }

  static int _floorDiv(int a, int b) {
    final q = a ~/ b;
    return (a % b != 0 && a < 0) ? q - 1 : q;
  }
}
