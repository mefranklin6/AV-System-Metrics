import 'dart:async';
import 'dart:convert';

import 'package:avsm_client/avsm_client.dart';

// Times are built in the local time zone, so tests read the same wherever
// they run.
final DateTime now = DateTime(2026, 11, 11, 14, 0);
String iso(DateTime local) =>
    local.toUtc().toIso8601String().replaceFirst(RegExp(r'\.\d+Z$|Z$'), '.000000Z');
String ago(Duration d) => iso(now.subtract(d));

Map<String, Object?> monitorJson([String state = 'live']) => {
  'state': state,
  'since': ago(const Duration(hours: 6)),
  'rooms': 3,
};

Map<String, Object?> clientJson(
  String name, {
  String presence = 'online',
  int total = 2,
  int disconnected = 0,
  int attention = 0,
  String? mainSource,
}) => {
  'clientname': name,
  'presence': {
    'state': presence,
    'last_seen_at': ago(
      presence == 'offline' ? const Duration(minutes: 7) : const Duration(seconds: 20),
    ),
    'last_heartbeat_at': ago(const Duration(minutes: 1)),
    'heartbeat_interval_seconds': 60,
    'interval_source': 'declared',
    'offline_after_seconds': 180,
  },
  'system_power': {'state': 'Started', 'since': ago(const Duration(hours: 2)), 'source': 'event'},
  'main_source': mainSource == null
      ? null
      : {'state': mainSource, 'since': ago(const Duration(minutes: 30)), 'source': 'event'},
  'devices': {'total': total, 'connected': total - disconnected, 'disconnected': disconnected},
  'attention_count': attention,
  'client_version': 'extron-python/2.2.0',
  'program_start': null,
  'status_at': null,
};

Map<String, Object?> offlineItem(String room) => {
  'id': 'room_offline/$room',
  'kind': 'room_offline',
  'clientname': room,
  'device': null,
  'opened_at': ago(const Duration(minutes: 4)),
  'updated_at': ago(const Duration(minutes: 4)),
  'summary': '$room has not reported for more than 3 minutes. It reports every 1 minute.',
  'facts': {
    'last_seen_at': ago(const Duration(minutes: 7)),
    'offline_after_seconds': 180,
    'heartbeat_interval_seconds': 60,
    'interval_source': 'declared',
  },
};

Map<String, Object?> disconnectedItem(String room, String device) => {
  'id': 'device_disconnected/$room/${Uri.encodeComponent(device)}',
  'kind': 'device_disconnected',
  'clientname': room,
  'device': device,
  'opened_at': ago(const Duration(minutes: 12)),
  'updated_at': ago(const Duration(minutes: 12)),
  'summary': '$device in $room is Disconnected.',
  'facts': {'state': 'Disconnected', 'since': ago(const Duration(minutes: 12)), 'source': 'event'},
};

Map<String, Object?> repeatedItem(String room, String device) => {
  'id': 'device_repeated_changes/$room/${Uri.encodeComponent(device)}',
  'kind': 'device_repeated_changes',
  'clientname': room,
  'device': device,
  'opened_at': ago(const Duration(minutes: 20)),
  'updated_at': ago(const Duration(minutes: 3)),
  'summary':
      '$device in $room changed between Connected and Disconnected 6 times in the last 30 minutes. '
      'The latest report is Disconnected.',
  'facts': {
    'changes': 6,
    'window_seconds': 1800,
    'last_change_state': 'Disconnected',
    'last_change_at': ago(const Duration(minutes: 3)),
  },
};

Map<String, Object?> repeatedlyOfflineItem(String room) => {
  'id': 'room_repeatedly_offline/$room',
  'kind': 'room_repeatedly_offline',
  'clientname': room,
  'device': null,
  'opened_at': ago(const Duration(minutes: 30)),
  'updated_at': ago(const Duration(minutes: 30)),
  'summary': '$room stopped reporting and then reported again 3 times in the last 2 hours.',
  'facts': {'returned_online_times': 3, 'window_seconds': 7200},
};

Map<String, Object?> deviceJson(String name, String? connection, {String? power}) => {
  'name': name,
  'connection': connection == null
      ? null
      : {'state': connection, 'since': ago(const Duration(minutes: 12)), 'source': 'event'},
  'power': power == null
      ? null
      : {'state': power, 'since': ago(const Duration(hours: 1)), 'source': 'snapshot'},
  'changes_in_window': connection == 'Disconnected' ? 1 : 0,
  'in_snapshot': power != null,
};

Map<String, Object?> eventJson(String room, String metric, String action, {int id = 1}) => {
  'id': id,
  'clientname': room,
  'event_timestamp': ago(const Duration(minutes: 12)),
  'metric': metric,
  'action': action,
  'event_id': 'e$id',
  'received_at': ago(const Duration(minutes: 12)),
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
}) => {
  'id': id,
  'clientname': room,
  'run': '6f1c2d3e-4b5a-4c6d-8e7f-0a1b2c3d4e5f',
  'seq': id,
  'at': ago(const Duration(minutes: 12)),
  'received_at': ago(const Duration(minutes: 12)),
  'type': type,
  'subject': subject,
  'label': label,
  'key': key,
  'value': value,
  'value_label': valueLabel,
  'cause': 'user',
};

/// A server for LiveStatusSync, driven by the test.
class FakeSource implements LiveStatusSource {
  FakeSource({List<Map<String, Object?>>? clients, List<Map<String, Object?>>? attention})
    : clients =
          clients ??
          [
            clientJson('SCI-101', disconnected: 1, attention: 2, mainSource: 'Lectern PC'),
            clientJson('LIB-210', presence: 'offline', attention: 1),
            clientJson('HOLT_155'),
          ],
      attention =
          attention ??
          [
            offlineItem('LIB-210'),
            disconnectedItem('SCI-101', 'Projector 1'),
            repeatedItem('SCI-101', 'Projector 1'),
          ];

  List<Map<String, Object?>> clients;
  List<Map<String, Object?>> attention;
  String position = 's1-10';
  final List<StreamController<SseFrame>> streams = [];

  @override
  Future<StatusClients> statusClients() async => StatusClients.fromJson(
    JsonReader({
      'server_time': iso(now),
      'monitor': monitorJson(),
      'stream_position': position,
      'clients': clients,
    }),
  );

  @override
  Future<StatusAttention> statusAttention() async => StatusAttention.fromJson(
    JsonReader({
      'server_time': iso(now),
      'monitor': monitorJson(),
      'stream_position': position,
      'attention': attention,
    }),
  );

  @override
  Future<StatusClient> statusClient(String name) async {
    final c = clients.firstWhere(
      (c) => c['clientname'] == name,
      orElse: () => throw const ApiException(ApiErrorKind.notFound, 'Not found.', statusCode: 404),
    );
    return StatusClient.fromJson(
      JsonReader({
        'server_time': iso(now),
        'monitor': monitorJson(),
        'stream_position': position,
        'client': c,
        'devices': [
          deviceJson('Projector 1', 'Disconnected', power: 'Started'),
          deviceJson('Display 2', 'Connected', power: 'Stopped'),
        ],
        'attention': <Object?>[],
        'recent_events': [eventJson(name, 'Projector 1', 'Disconnected')],
      }),
    );
  }

  @override
  Future<LiveStreamConnection> openStream({String? lastEventId}) async {
    final c = StreamController<SseFrame>();
    streams.add(c);
    return LiveStreamConnection(c.stream, () => c.close());
  }

  int _seq = 10;

  void send(String type, Object data) {
    _seq++;
    streams.last.add(SseEvent(id: 's1-$_seq', type: type, data: jsonEncode(data)));
  }
}
