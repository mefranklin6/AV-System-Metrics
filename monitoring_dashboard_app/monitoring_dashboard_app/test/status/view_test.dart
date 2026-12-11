import 'package:avsm_client/avsm_client.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:monitoring_dashboard_app/status/view.dart';

import '../helpers.dart';

void main() {
  final clients = {
    for (final j in [
      clientJson('SCI-101', disconnected: 1),
      clientJson('LIB-210', presence: 'offline'),
      clientJson('SCI-001'),
      clientJson('HOLT_155'),
    ])
      j['clientname'] as String: ClientStatus.fromJson(JsonReader(j)),
  };
  final attention = [
    for (final j in [offlineItem('LIB-210'), disconnectedItem('SCI-101', 'Projector 1')])
      AttentionItem.fromJson(JsonReader(j)),
  ];

  test('rooms needing attention come first, then by name', () {
    expect(roomRows(clients, attention).map((r) => r.name), [
      'LIB-210',
      'SCI-101',
      'HOLT_155',
      'SCI-001',
    ]);
    expect(roomRows(clients, attention, sort: RoomSort.name).map((r) => r.name), [
      'HOLT_155',
      'LIB-210',
      'SCI-001',
      'SCI-101',
    ]);
  });

  test('filters and search', () {
    expect(roomRows(clients, attention, filter: RoomFilter.offline).map((r) => r.name), [
      'LIB-210',
    ]);
    expect(roomRows(clients, attention, filter: RoomFilter.attention).length, 2);
    expect(roomRows(clients, attention, query: 'sci').map((r) => r.name), ['SCI-101', 'SCI-001']);
    expect(byBuilding(roomRows(clients, attention, sort: RoomSort.name)).keys, [
      'HOLT',
      'LIB',
      'SCI',
    ]);
    expect(attentionRows(attention, building: 'SCI').single.clientName, 'SCI-101');
    expect(attentionRows(attention, kind: 'room_offline').single.clientName, 'LIB-210');
    expect(attentionRows(attention, query: 'projector').single.clientName, 'SCI-101');
  });

  test('change summaries count presence changes and attention items', () {
    final offline = Map.of(clients)
      ..['SCI-001'] = ClientStatus.fromJson(JsonReader(clientJson('SCI-001', presence: 'offline')))
      ..['LIB-210'] = ClientStatus.fromJson(JsonReader(clientJson('LIB-210')));
    final summary = ChangeSummary()..add(clients, offline, {'a', 'b'}, {'b', 'c', 'd'});
    expect(
      summary.describe(),
      '1 room went offline. 1 room back online. 2 attention items opened. 1 attention item closed.',
    );
    expect(ChangeSummary().isEmpty, isTrue);
  });
}
