// Models for the avsm-api responses (Self_Hosted/api/openapi.yaml).
// Parsing is strict about types and lenient about values: an enum value
// this version does not know (from a newer server) is kept as text.

import 'errors.dart';

/// Reads one JSON object and turns any shape problem into an
/// [ApiException] of kind [ApiErrorKind.invalidResponse].
class JsonReader {
  JsonReader(Object? value, [this.path = 'response'])
    : _m = value is Map
          ? value.cast<String, Object?>()
          : throw ApiException.invalid('$path is not an object');

  final Map<String, Object?> _m;
  final String path;

  Map<String, Object?> get raw => _m;
  bool has(String key) => _m[key] != null;

  String string(String key) {
    final v = _m[key];
    if (v is! String) throw ApiException.invalid('$path.$key is not text');
    return v;
  }

  String? stringOrNull(String key) {
    final v = _m[key];
    if (v == null) return null;
    if (v is! String) throw ApiException.invalid('$path.$key is not text');
    return v;
  }

  int integer(String key) {
    final v = _m[key];
    if (v is! num) throw ApiException.invalid('$path.$key is not a number');
    return v.toInt();
  }

  int? integerOrNull(String key) => _m[key] == null ? null : integer(key);

  /// The value as JSON gives it: text, a number, true or false, a list, an
  /// object, or null.
  Object? value(String key) => _m[key];

  bool boolean(String key) {
    final v = _m[key];
    if (v is! bool) throw ApiException.invalid('$path.$key is not true or false');
    return v;
  }

  DateTime time(String key) {
    final t = timeOrNull(key);
    if (t == null) throw ApiException.invalid('$path.$key is missing');
    return t;
  }

  DateTime? timeOrNull(String key) {
    final v = _m[key];
    if (v == null) return null;
    final t = v is String ? DateTime.tryParse(v) : null;
    if (t == null || !t.isUtc) {
      throw ApiException.invalid('$path.$key is not a UTC timestamp');
    }
    return t;
  }

  JsonReader object(String key) => JsonReader(_m[key], '$path.$key');

  JsonReader? objectOrNull(String key) =>
      _m[key] == null ? null : JsonReader(_m[key], '$path.$key');

  List<T> list<T>(String key, T Function(JsonReader) parse) {
    final v = _m[key];
    if (v is! List) throw ApiException.invalid('$path.$key is not a list');
    return [for (var i = 0; i < v.length; i++) parse(JsonReader(v[i], '$path.$key[$i]'))];
  }
}

/// The live status engine's state (`monitor` in responses and messages).
class MonitorInfo {
  const MonitorInfo({required this.state, required this.since, required this.rooms});

  factory MonitorInfo.fromJson(JsonReader j) =>
      MonitorInfo(state: j.string('state'), since: j.time('since'), rooms: j.integer('rooms'));

  /// `starting`, `live`, or `reconnecting`.
  final String state;
  final DateTime since;
  final int rooms;

  bool get isLive => state == 'live';
}

/// A reported connection or power state.
class StateValue {
  const StateValue({required this.state, required this.since, required this.source});

  static StateValue? fromJson(JsonReader? j) => j == null
      ? null
      : StateValue(state: j.string('state'), since: j.time('since'), source: j.string('source'));

  /// `Connected`/`Disconnected`, `Started`/`Stopped`, or a source name for
  /// [ClientStatus.mainSource].
  final String state;

  /// The processor's time of the report that set this state.
  final DateTime since;

  /// `event` or `snapshot` (the room's heartbeat status).
  final String source;
}

class Presence {
  const Presence({
    required this.state,
    required this.lastSeenAt,
    required this.lastHeartbeatAt,
    required this.heartbeatIntervalSeconds,
    required this.intervalSource,
    required this.offlineAfterSeconds,
  });

  factory Presence.fromJson(JsonReader j) => Presence(
    state: j.string('state'),
    lastSeenAt: j.time('last_seen_at'),
    lastHeartbeatAt: j.timeOrNull('last_heartbeat_at'),
    heartbeatIntervalSeconds: j.integer('heartbeat_interval_seconds'),
    intervalSource: j.string('interval_source'),
    offlineAfterSeconds: j.integer('offline_after_seconds'),
  );

  /// `online`, `offline`, or `no_heartbeats`.
  final String state;
  final DateTime lastSeenAt;
  final DateTime? lastHeartbeatAt;
  final int heartbeatIntervalSeconds;

  /// `declared`, `observed`, or `assumed`.
  final String intervalSource;
  final int offlineAfterSeconds;
}

class DeviceCounts {
  const DeviceCounts({required this.total, required this.connected, required this.disconnected});

  factory DeviceCounts.fromJson(JsonReader j) => DeviceCounts(
    total: j.integer('total'),
    connected: j.integer('connected'),
    disconnected: j.integer('disconnected'),
  );

  final int total;
  final int connected;
  final int disconnected;
}

/// One room's current status.
class ClientStatus {
  const ClientStatus({
    required this.clientName,
    this.contract = 1,
    required this.presence,
    required this.systemPower,
    this.mainSource,
    required this.devices,
    required this.attentionCount,
    required this.clientVersion,
    required this.programStart,
    required this.statusAt,
  });

  factory ClientStatus.fromJson(JsonReader j) => ClientStatus(
    clientName: j.string('clientname'),
    contract: j.integerOrNull('contract') ?? 1,
    presence: Presence.fromJson(j.object('presence')),
    systemPower: StateValue.fromJson(j.objectOrNull('system_power')),
    mainSource: StateValue.fromJson(j.objectOrNull('main_source')),
    devices: DeviceCounts.fromJson(j.object('devices')),
    attentionCount: j.integer('attention_count'),
    clientVersion: j.stringOrNull('client_version'),
    programStart: j.timeOrNull('program_start'),
    statusAt: j.timeOrNull('status_at'),
  );

  final String clientName;

  /// The ingest contract the room reported with last: 1 (events and
  /// heartbeats) or 2 (runs and records). 1 from servers older than this
  /// field.
  final int contract;
  final Presence presence;
  final StateValue? systemPower;

  /// The source on the room's main display; its [StateValue.state] is the
  /// source name. Null when no source is known, and from servers older than
  /// this field.
  final StateValue? mainSource;
  final DeviceCounts devices;
  final int attentionCount;
  final String? clientVersion;
  final DateTime? programStart;
  final DateTime? statusAt;
}

/// One device in a room.
class DeviceStatus {
  const DeviceStatus({
    required this.name,
    required this.connection,
    required this.power,
    required this.changesInWindow,
    required this.inSnapshot,
  });

  factory DeviceStatus.fromJson(JsonReader j) => DeviceStatus(
    name: j.string('name'),
    connection: StateValue.fromJson(j.objectOrNull('connection')),
    power: StateValue.fromJson(j.objectOrNull('power')),
    changesInWindow: j.integer('changes_in_window'),
    inSnapshot: j.boolean('in_snapshot'),
  );

  final String name;
  final StateValue? connection;
  final StateValue? power;

  /// Changes between Connected and Disconnected within the server's
  /// repeated-changes window.
  final int changesInWindow;

  /// Listed in the room's latest heartbeat status.
  final bool inSnapshot;
}

/// The facts behind an attention item. Which are present depends on the
/// item's kind.
class AttentionFacts {
  AttentionFacts.fromJson(JsonReader j)
    : lastSeenAt = j.timeOrNull('last_seen_at'),
      offlineAfterSeconds = j.integerOrNull('offline_after_seconds'),
      heartbeatIntervalSeconds = j.integerOrNull('heartbeat_interval_seconds'),
      intervalSource = j.stringOrNull('interval_source'),
      state = j.stringOrNull('state'),
      since = j.timeOrNull('since'),
      source = j.stringOrNull('source'),
      changes = j.integerOrNull('changes'),
      windowSeconds = j.integerOrNull('window_seconds'),
      lastChangeState = j.stringOrNull('last_change_state'),
      lastChangeAt = j.timeOrNull('last_change_at'),
      returnedOnlineTimes = j.integerOrNull('returned_online_times');

  final DateTime? lastSeenAt;
  final int? offlineAfterSeconds;
  final int? heartbeatIntervalSeconds;
  final String? intervalSource;
  final String? state;
  final DateTime? since;
  final String? source;
  final int? changes;
  final int? windowSeconds;
  final String? lastChangeState;
  final DateTime? lastChangeAt;
  final int? returnedOnlineTimes;
}

/// Attention item kinds, in the server's order.
abstract final class AttentionKind {
  static const roomOffline = 'room_offline';
  static const deviceDisconnected = 'device_disconnected';
  static const deviceRepeatedChanges = 'device_repeated_changes';
  static const roomRepeatedlyOffline = 'room_repeatedly_offline';

  static const order = [
    roomOffline,
    deviceDisconnected,
    deviceRepeatedChanges,
    roomRepeatedlyOffline,
  ];
}

class AttentionItem {
  const AttentionItem({
    required this.id,
    required this.kind,
    required this.clientName,
    required this.device,
    required this.openedAt,
    required this.updatedAt,
    required this.summary,
    required this.facts,
  });

  factory AttentionItem.fromJson(JsonReader j) => AttentionItem(
    id: j.string('id'),
    kind: j.string('kind'),
    clientName: j.string('clientname'),
    device: j.stringOrNull('device'),
    openedAt: j.time('opened_at'),
    updatedAt: j.time('updated_at'),
    summary: j.string('summary'),
    facts: AttentionFacts.fromJson(j.object('facts')),
  );

  final String id;
  final String kind;
  final String clientName;
  final String? device;
  final DateTime openedAt;
  final DateTime updatedAt;

  /// One factual sentence from the server. Do not parse it.
  final String summary;
  final AttentionFacts facts;

  /// The server's order: by kind, then newest [openedAt] first.
  static int compare(AttentionItem a, AttentionItem b) {
    int rank(String k) {
      final i = AttentionKind.order.indexOf(k);
      return i < 0 ? AttentionKind.order.length : i;
    }

    final byKind = rank(a.kind).compareTo(rank(b.kind));
    if (byKind != 0) return byKind;
    final byOpened = b.openedAt.compareTo(a.openedAt);
    return byOpened != 0 ? byOpened : a.id.compareTo(b.id);
  }
}

/// Something a room reported: a contract 1 [LiveEvent] or a contract 2
/// [LiveRecord].
sealed class Activity {
  const Activity();

  /// The server's ID, unique per kind; null from older servers.
  int? get id;
  String get clientName;

  /// When it happened, by the room's clock.
  DateTime get at;

  /// When the server received it.
  DateTime get receivedAt;
}

/// One stored event (heartbeats are never sent on the live stream).
class LiveEvent extends Activity {
  const LiveEvent({
    required this.id,
    required this.clientName,
    required this.eventTimestamp,
    required this.metric,
    required this.action,
    required this.eventId,
    required this.receivedAt,
  });

  factory LiveEvent.fromJson(JsonReader j) => LiveEvent(
    id: j.integerOrNull('id'),
    clientName: j.string('clientname'),
    eventTimestamp: j.time('event_timestamp'),
    metric: j.string('metric'),
    action: j.string('action'),
    eventId: j.string('event_id'),
    receivedAt: j.time('received_at'),
  );

  @override
  final int? id;
  @override
  final String clientName;

  /// The processor's clock.
  final DateTime eventTimestamp;
  final String metric;
  final String action;
  final String eventId;

  /// The server's clock.
  @override
  final DateTime receivedAt;

  @override
  DateTime get at => eventTimestamp;
}

/// Record types of ingest contract v2.
abstract final class RecordType {
  static const manifest = 'manifest';
  static const state = 'state';
  static const event = 'event';
  static const measure = 'measure';
}

/// One contract v2 record: a state, event or measure (manifests are never
/// sent on the live stream).
class LiveRecord extends Activity {
  const LiveRecord({
    required this.id,
    required this.clientName,
    required this.run,
    required this.seq,
    required this.at,
    required this.receivedAt,
    required this.type,
    this.subject,
    this.label,
    this.key,
    this.value,
    this.valueLabel,
    this.cause,
  });

  factory LiveRecord.fromJson(JsonReader j) => LiveRecord(
    id: j.integer('id'),
    clientName: j.string('clientname'),
    run: j.string('run'),
    seq: j.integer('seq'),
    at: j.time('at'),
    receivedAt: j.time('received_at'),
    type: j.string('type'),
    subject: j.stringOrNull('subject'),
    label: j.stringOrNull('label'),
    key: j.stringOrNull('key'),
    value: j.value('value'),
    valueLabel: j.stringOrNull('value_label'),
    cause: j.stringOrNull('cause'),
  );

  @override
  final int id;
  @override
  final String clientName;

  /// The program run (one start of the room's control program).
  final String run;
  final int seq;

  /// The room's clock.
  @override
  final DateTime at;
  @override
  final DateTime receivedAt;

  /// A [RecordType].
  final String type;

  /// The subject's ID, such as `projector-1`, or `room`.
  final String? subject;

  /// The subject's label from the run's manifest; null when not declared.
  final String? label;

  /// The state's attribute, or the event's or measure's name.
  final String? key;

  /// Text, a number, true or false, or null.
  final Object? value;

  /// For a `source` state, the selected source's label.
  final String? valueLabel;
  final String? cause;

  /// [label], else [subject], else an empty string.
  String get name => label ?? subject ?? '';
}

/// The sign-in session.
class Session {
  const Session({required this.username, required this.expiresAt, required this.idleTimeout});

  factory Session.fromJson(JsonReader j) => Session(
    username: j.string('username'),
    expiresAt: j.time('expires_at'),
    idleTimeout: Duration(seconds: j.integer('idle_timeout_seconds')),
  );

  final String username;
  final DateTime expiresAt;
  final Duration idleTimeout;
}

/// `GET /api/v1/info`, the parts the apps show.
class ServerInfo {
  const ServerInfo({
    required this.serverTime,
    required this.firstEvent,
    required this.lastEvent,
    required this.purgeStatus,
    required this.purgeFinishedAt,
    required this.retentionDays,
    required this.tlsMode,
    required this.tlsExpiresAt,
    required this.monitor,
  });

  factory ServerInfo.fromJson(JsonReader j) {
    final range = j.object('activity_range');
    final purge = j.object('heartbeat_purge');
    final tls = j.object('tls');
    return ServerInfo(
      serverTime: j.time('server_time'),
      firstEvent: range.timeOrNull('first_event'),
      lastEvent: range.timeOrNull('last_event'),
      purgeStatus: purge.stringOrNull('enabled_status'),
      purgeFinishedAt: purge.timeOrNull('finished_at'),
      retentionDays: purge.integerOrNull('retention_days'),
      tlsMode: tls.string('mode'),
      tlsExpiresAt: tls.timeOrNull('expires_at'),
      monitor: MonitorInfo.fromJson(j.object('monitor')),
    );
  }

  final DateTime serverTime;
  final DateTime? firstEvent;
  final DateTime? lastEvent;

  /// `running`, `succeeded`, `failed`, or null when none has run.
  final String? purgeStatus;
  final DateTime? purgeFinishedAt;
  final int? retentionDays;

  /// `self-signed`, `provided`, or `off`.
  final String tlsMode;
  final DateTime? tlsExpiresAt;
  final MonitorInfo monitor;
}

/// `GET /api/v1/status/clients`.
class StatusClients {
  const StatusClients({
    required this.serverTime,
    required this.monitor,
    required this.position,
    required this.clients,
  });

  factory StatusClients.fromJson(JsonReader j) => StatusClients(
    serverTime: j.time('server_time'),
    monitor: MonitorInfo.fromJson(j.object('monitor')),
    position: StreamPosition.parseOrThrow(j.string('stream_position')),
    clients: j.list('clients', ClientStatus.fromJson),
  );

  final DateTime serverTime;
  final MonitorInfo monitor;
  final StreamPosition position;
  final List<ClientStatus> clients;
}

/// `GET /api/v1/status/clients/{clientname}`.
class StatusClient {
  const StatusClient({
    required this.serverTime,
    required this.monitor,
    required this.position,
    required this.client,
    required this.devices,
    required this.attention,
    required this.recentEvents,
    this.recentRecords = const [],
  });

  factory StatusClient.fromJson(JsonReader j) => StatusClient(
    serverTime: j.time('server_time'),
    monitor: MonitorInfo.fromJson(j.object('monitor')),
    position: StreamPosition.parseOrThrow(j.string('stream_position')),
    client: ClientStatus.fromJson(j.object('client')),
    devices: j.list('devices', DeviceStatus.fromJson),
    attention: j.list('attention', AttentionItem.fromJson),
    recentEvents: j.list('recent_events', LiveEvent.fromJson),
    recentRecords: j.has('recent_records')
        ? j.list('recent_records', LiveRecord.fromJson)
        : const [],
  );

  final DateTime serverTime;
  final MonitorInfo monitor;
  final StreamPosition position;
  final ClientStatus client;
  final List<DeviceStatus> devices;
  final List<AttentionItem> attention;

  /// Newest first. Empty for a contract 2 room.
  final List<LiveEvent> recentEvents;

  /// Newest first. Empty for a contract 1 room, and from servers older than
  /// this field.
  final List<LiveRecord> recentRecords;

  /// [recentEvents] and [recentRecords] together, newest first.
  List<Activity> get recentActivity =>
      <Activity>[...recentEvents, ...recentRecords]..sort((a, b) => b.at.compareTo(a.at));
}

/// `GET /api/v1/status/attention`.
class StatusAttention {
  const StatusAttention({
    required this.serverTime,
    required this.monitor,
    required this.position,
    required this.attention,
  });

  factory StatusAttention.fromJson(JsonReader j) => StatusAttention(
    serverTime: j.time('server_time'),
    monitor: MonitorInfo.fromJson(j.object('monitor')),
    position: StreamPosition.parseOrThrow(j.string('stream_position')),
    attention: j.list('attention', AttentionItem.fromJson),
  );

  final DateTime serverTime;
  final MonitorInfo monitor;
  final StreamPosition position;
  final List<AttentionItem> attention;
}

/// A live stream position, `<instance>-<sequence>`. The instance changes
/// every time the server starts; sequences only compare within one.
class StreamPosition implements Comparable<StreamPosition> {
  const StreamPosition(this.instance, this.sequence);

  static StreamPosition? tryParse(String value) {
    final dash = value.lastIndexOf('-');
    if (dash <= 0) return null;
    final seq = int.tryParse(value.substring(dash + 1));
    if (seq == null || seq < 0) return null;
    return StreamPosition(value.substring(0, dash), seq);
  }

  static StreamPosition parseOrThrow(String value) =>
      tryParse(value) ?? (throw ApiException.invalid('stream_position is not valid'));

  final String instance;
  final int sequence;

  bool sameInstance(StreamPosition other) => other.instance == instance;

  /// Compares sequences; only meaningful for the [sameInstance].
  @override
  int compareTo(StreamPosition other) => sequence.compareTo(other.sequence);

  @override
  bool operator ==(Object other) =>
      other is StreamPosition && other.instance == instance && other.sequence == sequence;

  @override
  int get hashCode => Object.hash(instance, sequence);

  @override
  String toString() => '$instance-$sequence';
}
