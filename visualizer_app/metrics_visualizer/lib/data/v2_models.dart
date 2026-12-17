// Data from rooms that report with ingest contract v2
// (Ingest_Contract_v2.md at the repository root), as the API server's
// /api/v1/records and /api/v1/runs return it.

import 'models.dart';

/// One stored v2 record: a state, event or measure.
class V2Record implements Comparable<V2Record>, TimelineEvent {
  const V2Record({
    required this.clientName,
    required this.run,
    required this.seq,
    required this.at,
    required this.type,
    this.subject,
    this.label,
    this.key,
    this.value,
    this.valueLabel,
    this.cause,
    this.db,
    this.receivedAt,
  });

  @override
  final String clientName;

  /// The program run (one start of the room's control program).
  final String run;
  final int seq;

  /// When it happened, by the room's clock (UTC).
  final DateTime at;

  /// `manifest`, `state`, `event` or `measure`.
  final String type;

  /// A subject ID such as `projector-1`, or `room`; null for manifests.
  final String? subject;

  /// The subject's label from the run's manifest.
  final String? label;

  /// The state attribute, or the event's or measure's name.
  final String? key;

  /// Text, a number, true or false, or null.
  final Object? value;

  /// For a `source` state, the selected source's label.
  final String? valueLabel;
  final String? cause;

  /// For a `level` state, the device gain in dB, when reported.
  final double? db;
  final DateTime? receivedAt;

  @override
  DateTime get timestamp => at;

  @override
  String get name => label ?? (subject == 'room' ? 'Room' : subject ?? type);

  @override
  String get detail {
    final k = key ?? type;
    final v = valueLabel ?? _valueText(value);
    return v == null ? k : '$k: $v';
  }

  static String? _valueText(Object? v) => switch (v) {
        null => null,
        bool b => b ? 'yes' : 'no',
        double d when d == d.truncateToDouble() && d.abs() < 1e15 => d.toInt().toString(),
        _ => '$v',
      };

  @override
  int compareTo(V2Record other) {
    final byTime = at.compareTo(other.at);
    if (byTime != 0) return byTime;
    final byRun = run.compareTo(other.run);
    return byRun != 0 ? byRun : seq.compareTo(other.seq);
  }

  @override
  String toString() => 'V2Record($clientName, ${at.toIso8601String()}, $name, $detail)';
}

/// The start of a v2 program run, as a timeline entry: v2 has no
/// program-start record, the new run marks it.
class V2RunStart implements TimelineEvent {
  const V2RunStart({required this.clientName, required this.timestamp, required this.run, this.agent});

  @override
  final String clientName;
  @override
  final DateTime timestamp;
  final String run;
  final String? agent;

  @override
  String get name => 'Program run';

  @override
  String get detail => 'started';
}

/// One declared subject of a run.
class V2Subject {
  const V2Subject({
    required this.id,
    required this.kind,
    required this.label,
    this.main = false,
    this.extra = const {},
  });

  final String id;

  /// `device`, `output`, `source`, `channel`, `control`, `panel`, ...
  final String kind;
  final String label;

  /// The room's main output.
  final bool main;

  /// Other declared fields, such as a device's `type` or a control's `role`.
  final Map<String, Object?> extra;
}

/// One run of a room's control program, with its current manifest.
class V2Run {
  const V2Run({
    required this.clientName,
    required this.run,
    required this.firstSeenAt,
    required this.lastSeenAt,
    this.startedAt,
    this.agent,
    this.subjects = const [],
  });

  final String clientName;
  final String run;
  final DateTime firstSeenAt;
  final DateTime lastSeenAt;

  /// The program start, by the room's clock.
  final DateTime? startedAt;
  final String? agent;
  final List<V2Subject> subjects;
}
