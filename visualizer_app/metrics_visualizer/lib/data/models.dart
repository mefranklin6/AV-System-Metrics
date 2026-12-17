// Core data model shared by every data source (CSV import, Analytics API,
// demo data) and by the analytics engine. Keep this file free of Flutter
// imports so it can be used inside isolates and pure-Dart tests.

import 'v2_models.dart';

export 'v2_models.dart';

/// The action string the clients use for uptime pings.
const String heartbeatAction = 'Heartbeat';

/// Something a room reported, as the analytics timeline and the UI see it:
/// a v1 [MetricEvent], a v2 [V2Record], or the start of a v2 program run
/// ([V2RunStart]).
abstract interface class TimelineEvent {
  /// The room, such as `BSS_245`.
  String get clientName;

  /// When it happened on the control processor, UTC.
  DateTime get timestamp;

  /// What it concerns, as reported: a v1 metric, or a v2 subject's label.
  String get name;

  /// What happened, as reported: a v1 action, or a v2 attribute or event
  /// with its value.
  String get detail;
}

/// One non-heartbeat row from `metric_events`.
///
/// Heartbeats are never stored as [MetricEvent]s; they are aggregated into
/// [HeartbeatBucket]s because they make up the large majority of rows.
class MetricEvent implements Comparable<MetricEvent>, TimelineEvent {
  const MetricEvent({
    required this.clientName,
    required this.timestamp,
    required this.metric,
    required this.action,
    this.eventId,
    this.receivedAt,
  });

  /// The sender, normally a room such as `BSS_245`.
  @override
  final String clientName;

  /// When the event happened on the control processor, always UTC.
  @override
  final DateTime timestamp;

  /// What was measured, such as `Projector 1`, `Source - HDMI 1` or `Volume Up Pressed`.
  final String metric;

  /// What happened, such as `Started`, `Stopped`, `Trace` or a custom action.
  final String action;

  /// Server-assigned UUID, when the source provides it.
  final String? eventId;

  /// When the server received the event (UTC), when the source provides it.
  final DateTime? receivedAt;

  @override
  String get name => metric;

  @override
  String get detail => action;

  @override
  int compareTo(MetricEvent other) {
    final byTime = timestamp.compareTo(other.timestamp);
    if (byTime != 0) return byTime;
    return (eventId ?? '').compareTo(other.eventId ?? '');
  }

  @override
  String toString() =>
      'MetricEvent($clientName, ${timestamp.toIso8601String()}, $metric, $action)';
}

/// Number of heartbeats a client sent during one UTC hour. For a room on
/// ingest contract v2, the number of batches the server accepted from it in
/// that hour.
class HeartbeatBucket {
  const HeartbeatBucket({
    required this.clientName,
    required this.hourStart,
    required this.count,
  });

  final String clientName;

  /// Start of the UTC hour (minutes, seconds and sub-seconds are zero).
  final DateTime hourStart;

  final int count;
}

/// Where a [Dataset] came from, for display and accessibility announcements.
enum DatasetOrigin { csv, api, demo }

/// Everything the analytics engine needs. Immutable once built.
class Dataset {
  Dataset({
    required List<MetricEvent> events,
    required List<HeartbeatBucket> heartbeats,
    List<V2Record> records = const [],
    List<V2Run> runs = const [],
    required this.rangeStart,
    required this.rangeEnd,
    required this.origin,
    required this.description,
    this.heartbeatRetentionDays,
    this.skippedRows = 0,
    List<String> warnings = const [],
  })  : events = List.unmodifiable(List.of(events)..sort()),
        heartbeats = List.unmodifiable(heartbeats),
        records = List.unmodifiable(List.of(records)..sort()),
        runs = List.unmodifiable(runs),
        warnings = List.unmodifiable(warnings);

  /// Non-heartbeat events sorted by timestamp ascending.
  final List<MetricEvent> events;

  /// Hourly heartbeat counts. Empty when the source had no heartbeats.
  final List<HeartbeatBucket> heartbeats;

  /// Records from rooms on ingest contract v2, sorted by time ascending.
  final List<V2Record> records;

  /// The program runs those records belong to, with their manifests.
  final List<V2Run> runs;

  /// v1 events plus v2 records.
  int get activityCount => events.length + records.length;

  /// Inclusive start of the period this dataset covers (UTC).
  final DateTime rangeStart;

  /// Exclusive end of the period this dataset covers (UTC).
  final DateTime rangeEnd;

  final DatasetOrigin origin;

  /// Human-readable source, such as a file name or server host.
  final String description;

  /// Server heartbeat retention, when known. Heartbeats older than this were
  /// purged, so missing heartbeats before that cutoff do not mean "offline".
  final int? heartbeatRetentionDays;

  /// Rows the importer could not parse.
  final int skippedRows;

  /// Plain-language notes from the importer that users should see, such
  /// as how ambiguous spreadsheet dates were read.
  final List<String> warnings;

  /// All client names present in events or heartbeats, sorted.
  late final List<String> clientNames = {
    for (final e in events) e.clientName,
    for (final h in heartbeats) h.clientName,
    for (final r in records) r.clientName,
  }.toList()
    ..sort();

  bool get isEmpty => events.isEmpty && heartbeats.isEmpty && records.isEmpty;

  /// Returns a dataset restricted to [clients] (null = all) and to the
  /// half-open window [from, to) (null = keep the current bound).
  Dataset filter({Set<String>? clients, DateTime? from, DateTime? to}) {
    final start = from ?? rangeStart;
    final end = to ?? rangeEnd;
    bool keepClient(String c) => clients == null || clients.contains(c);
    return Dataset(
      events: [
        for (final e in events)
          if (keepClient(e.clientName) &&
              !e.timestamp.isBefore(start) &&
              e.timestamp.isBefore(end))
            e,
      ],
      heartbeats: [
        for (final h in heartbeats)
          if (keepClient(h.clientName) &&
              !h.hourStart.isBefore(start.subtract(const Duration(hours: 1))) &&
              h.hourStart.isBefore(end))
            h,
      ],
      records: [
        for (final r in records)
          if (keepClient(r.clientName) &&
              !r.at.isBefore(start) &&
              r.at.isBefore(end))
            r,
      ],
      // A run's manifest names its subjects for the whole run, so every run
      // of a kept room stays.
      runs: [
        for (final r in runs)
          if (keepClient(r.clientName)) r,
      ],
      rangeStart: start,
      rangeEnd: end,
      origin: origin,
      description: description,
      heartbeatRetentionDays: heartbeatRetentionDays,
      skippedRows: skippedRows,
      warnings: warnings,
    );
  }
}
