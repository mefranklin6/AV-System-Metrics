// JSON builders matching Self_Hosted/api/openapi.yaml.

const t0 = '2026-11-11T00:00:00.000000Z';
const t1 = '2026-11-11T00:01:00.000000Z';
const t2 = '2026-11-11T00:02:00.000000Z';

Map<String, Object?> monitorJson([String state = 'live']) => {
  'state': state,
  'since': t0,
  'rooms': 2,
};

Map<String, Object?> clientJson(
  String name, {
  String presence = 'online',
  int disconnected = 0,
  int attention = 0,
  String? mainSource,
  int contract = 1,
}) => {
  'clientname': name,
  'contract': contract,
  'presence': {
    'state': presence,
    'last_seen_at': t1,
    'last_heartbeat_at': t1,
    'heartbeat_interval_seconds': 60,
    'interval_source': 'declared',
    'offline_after_seconds': 180,
  },
  'system_power': {'state': 'Started', 'since': t0, 'source': 'event'},
  'main_source': mainSource == null
      ? null
      : {'state': mainSource, 'since': t1, 'source': 'snapshot'},
  'devices': {'total': 1, 'connected': 1 - disconnected, 'disconnected': disconnected},
  'attention_count': attention,
  'client_version': 'extron-python/2.2.0',
  'program_start': null,
  'status_at': null,
};

Map<String, Object?> deviceJson(String name, String connection) => {
  'name': name,
  'connection': {'state': connection, 'since': t1, 'source': 'event'},
  'power': null,
  'changes_in_window': 1,
  'in_snapshot': false,
};

Map<String, Object?> attentionJson(String room, String device) => {
  'id': 'device_disconnected/$room/${Uri.encodeComponent(device)}',
  'kind': 'device_disconnected',
  'clientname': room,
  'device': device,
  'opened_at': t1,
  'updated_at': t1,
  'summary': '$device in $room is Disconnected.',
  'facts': {'state': 'Disconnected', 'since': t1, 'source': 'event'},
};

Map<String, Object?> eventJson(String room, String metric, String action, {int id = 1}) => {
  'id': id,
  'clientname': room,
  'event_timestamp': t1,
  'metric': metric,
  'action': action,
  'event_id': 'e$id',
  'received_at': t2,
};

Map<String, Object?> recordJson(
  String room,
  String subject,
  String key,
  Object? value, {
  int id = 1,
  String type = 'state',
  String? label,
  String? valueLabel,
  String at = t1,
}) => {
  'id': id,
  'clientname': room,
  'run': '6f1c2d3e-4b5a-4c6d-8e7f-0a1b2c3d4e5f',
  'seq': id,
  'at': at,
  'received_at': t2,
  'type': type,
  'subject': subject,
  'label': label,
  'key': key,
  'value': value,
  'value_label': valueLabel,
  'cause': null,
};

Map<String, Object?> clientsResponse(String position, List<Map<String, Object?>> clients) => {
  'server_time': t2,
  'monitor': monitorJson(),
  'stream_position': position,
  'clients': clients,
};

Map<String, Object?> attentionResponse(String position, List<Map<String, Object?>> items) => {
  'server_time': t2,
  'monitor': monitorJson(),
  'stream_position': position,
  'attention': items,
};

Map<String, Object?> roomResponse(
  String position,
  String room, {
  List<Map<String, Object?>> devices = const [],
  List<Map<String, Object?>> events = const [],
  List<Map<String, Object?>> records = const [],
}) => {
  'server_time': t2,
  'monitor': monitorJson(),
  'stream_position': position,
  'client': clientJson(room),
  'devices': devices,
  'attention': <Object?>[],
  'recent_events': events,
  'recent_records': records,
};
