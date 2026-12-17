// Wording and formatting for live status. Plain Dart (no Flutter), so it
// is unit-tested directly.
//
// Every text here states what the data shows: states, counts, times and
// durations. It never suggests a cause or an action and never judges
// (test/status/wording_test.dart checks a forbidden-word list), the same
// rule the server's attention summaries follow.

import 'package:avsm_client/avsm_client.dart';
import 'package:intl/intl.dart';

String plural(int n, String unit) => n == 1 ? '1 $unit' : '$n ${unit}s';

/// "45 seconds", "12 minutes", "1 hour 5 minutes", "2 days 4 hours": the
/// two largest units.
String formatPeriod(Duration d) {
  if (d.isNegative) d = Duration.zero;
  if (d < const Duration(minutes: 1)) return plural(d.inSeconds, 'second');
  final parts = <String>[];
  final days = d.inDays;
  final hours = d.inHours % 24;
  final minutes = d.inMinutes % 60;
  if (days > 0) parts.add(plural(days, 'day'));
  if (hours > 0) parts.add(plural(hours, 'hour'));
  if (minutes > 0) parts.add(plural(minutes, 'minute'));
  return parts.take(2).join(' ');
}

String formatTimes(int n) => n == 1 ? 'once' : '$n times';

/// Formats times in the reader's time zone relative to [now].
class TimeText {
  TimeText(this.now, {this.use24Hour = false});

  final DateTime now;
  final bool use24Hour;

  DateFormat get _timeFormat => use24Hour ? DateFormat.Hm() : DateFormat.jm();
  DateFormat get _timeSecondsFormat => use24Hour ? DateFormat.Hms() : DateFormat.jms();

  // CLDR puts a narrow no-break space before AM/PM; use a plain space so
  // times look the same in every font.
  static String _plain(String s) => s.replaceAll('\u202F', ' ');
  String _time(DateTime local) => _plain(_timeFormat.format(local));

  /// "2:05 PM" today, "Tue 2:05 PM" this week, "Nov 3, 2:05 PM" otherwise.
  String clock(DateTime t) {
    final local = t.toLocal();
    final today = now.toLocal();
    final day = DateTime(local.year, local.month, local.day);
    final days = DateTime(today.year, today.month, today.day).difference(day).inDays;
    if (days == 0) return _time(local);
    if (days > 0 && days < 7) return '${DateFormat.E().format(local)} ${_time(local)}';
    if (local.year == today.year) return '${DateFormat.MMMd().format(local)}, ${_time(local)}';
    return '${DateFormat.yMMMd().format(local)}, ${_time(local)}';
  }

  /// "2:05:31 PM", for the time of the last update.
  String clockSeconds(DateTime t) => _plain(_timeSecondsFormat.format(t.toLocal()));

  /// "12 minutes ago"; "less than a minute ago" under a minute.
  String ago(DateTime t) {
    final d = now.difference(t);
    if (d < const Duration(minutes: 1)) return 'less than a minute ago';
    return '${formatPeriod(d)} ago';
  }

  /// "2:05 PM (12 minutes ago)".
  String clockAgo(DateTime t) => '${clock(t)} (${ago(t)})';

  /// "since 2:05 PM (12 minutes)".
  String since(DateTime t) {
    final d = now.difference(t);
    final period = d < const Duration(minutes: 1) ? 'less than a minute' : formatPeriod(d);
    return 'since ${clock(t)} ($period)';
  }
}

String presenceLabel(String state) => switch (state) {
  'online' => 'Online',
  'offline' => 'Offline',
  'no_heartbeats' => 'No heartbeats',
  _ => state,
};

String kindLabel(String kind) => switch (kind) {
  AttentionKind.roomOffline => 'Room offline',
  AttentionKind.deviceDisconnected => 'Device disconnected',
  AttentionKind.deviceRepeatedChanges => 'Repeated changes',
  AttentionKind.roomRepeatedlyOffline => 'Room repeatedly offline',
  _ => kind,
};

String intervalText(int seconds, String source) {
  final period = formatPeriod(Duration(seconds: seconds));
  return switch (source) {
    'declared' => 'Reports every $period',
    'observed' => 'Has been reporting about every $period',
    _ => 'Interval not known; $period assumed',
  };
}

/// What a room reported, as the name it concerns and what it said: an
/// event's metric and action, or a record's label (or subject) and its key
/// and value. A record's cause is left out.
({String name, String what}) activityText(Activity a) => switch (a) {
  LiveEvent e => (name: e.metric, what: e.action),
  LiveRecord r => (
    name: r.label ?? (r.subject == 'room' ? 'Room' : r.subject ?? r.type),
    what: _recordWhat(r),
  ),
};

String _recordWhat(LiveRecord r) {
  final key = r.key ?? r.type;
  final value = r.valueLabel ?? _valueText(r.value);
  return value == null ? key : '$key: $value';
}

String? _valueText(Object? v) => switch (v) {
  null => null,
  bool b => b ? 'yes' : 'no',
  double d when d == d.truncateToDouble() && d.abs() < 1e15 => d.toInt().toString(),
  _ => '$v',
};

/// "Disconnected since 2:05 PM (12 minutes)", or "Not reported".
String stateText(StateValue? v, TimeText t) {
  if (v == null) return 'Not reported';
  final from = v.source == 'snapshot' ? ', from the room\'s status report' : '';
  return '${v.state} ${t.since(v.since)}$from';
}

/// The facts behind an attention item, one line each, with times in the
/// reader's time zone. The server's `summary` comes first in the UI.
List<String> attentionFacts(AttentionItem item, TimeText t) {
  final f = item.facts;
  final lines = <String>[];
  switch (item.kind) {
    case AttentionKind.roomOffline:
      if (f.lastSeenAt != null) lines.add('Last report: ${t.clockAgo(f.lastSeenAt!)}');
      if (f.heartbeatIntervalSeconds != null) {
        lines.add(intervalText(f.heartbeatIntervalSeconds!, f.intervalSource ?? 'assumed'));
      }
      if (f.offlineAfterSeconds != null) {
        lines.add(
          'Shown as offline after '
          '${formatPeriod(Duration(seconds: f.offlineAfterSeconds!))} without a report',
        );
      }
    case AttentionKind.deviceDisconnected:
      if (f.since != null) {
        lines.add('${f.state ?? 'Disconnected'} ${t.since(f.since!)}');
      }
      if (f.source == 'snapshot') lines.add('From the room\'s latest status report');
    case AttentionKind.deviceRepeatedChanges:
      if (f.changes != null && f.windowSeconds != null) {
        lines.add(
          '${plural(f.changes!, 'change')} in the last '
          '${formatPeriod(Duration(seconds: f.windowSeconds!))}',
        );
      }
      if (f.lastChangeState != null && f.lastChangeAt != null) {
        lines.add('Latest: ${f.lastChangeState} at ${t.clockAgo(f.lastChangeAt!)}');
      }
    case AttentionKind.roomRepeatedlyOffline:
      if (f.returnedOnlineTimes != null && f.windowSeconds != null) {
        lines.add(
          'Offline and back ${formatTimes(f.returnedOnlineTimes!)} in the last '
          '${formatPeriod(Duration(seconds: f.windowSeconds!))}',
        );
      }
  }
  lines.add('Listed ${t.since(item.openedAt)}');
  return lines;
}

/// The building part of a room name: the letters before the first
/// separator or digit ("SCI-101" and "SCI 2" are in "SCI"). Names without
/// one are grouped under "Other".
String buildingOf(String clientName) {
  final match = RegExp(r'^([^\s\-_.\d]+)[\s\-_.\d]').firstMatch(clientName);
  final b = match?.group(1);
  return b == null || b.isEmpty ? 'Other' : b.toUpperCase();
}
