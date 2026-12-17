import 'package:avsm_client/avsm_client.dart';
import 'package:test/test.dart';

import 'fixtures.dart';

void main() {
  test('parses the status responses', () {
    final clients = StatusClients.fromJson(
      JsonReader(clientsResponse('abc-12', [clientJson('SCI-101', disconnected: 1, attention: 1)])),
    );
    expect(clients.position, const StreamPosition('abc', 12));
    final c = clients.clients.single;
    expect(c.presence.state, 'online');
    expect(c.presence.lastSeenAt, DateTime.utc(2026, 11, 11, 0, 1));
    expect(c.systemPower!.state, 'Started');
    expect(c.mainSource, isNull);
    expect(c.devices.disconnected, 1);
    final withSource = ClientStatus.fromJson(
      JsonReader(clientJson('SCI-102', mainSource: 'Lectern PC')),
    );
    expect(withSource.mainSource!.state, 'Lectern PC');
    expect(withSource.mainSource!.source, 'snapshot');
    // A server older than main_source leaves the key out.
    final older = clientJson('SCI-103')..remove('main_source');
    expect(ClientStatus.fromJson(JsonReader(older)).mainSource, isNull);
    expect(c.programStart, isNull);

    final room = StatusClient.fromJson(
      JsonReader(
        roomResponse(
          'abc-13',
          'SCI-101',
          devices: [deviceJson('Projector 1', 'Disconnected')],
          events: [eventJson('SCI-101', 'Projector 1', 'Disconnected')],
        ),
      ),
    );
    expect(room.devices.single.connection!.state, 'Disconnected');
    expect(room.devices.single.power, isNull);
    expect(room.recentEvents.single.eventId, 'e1');
    expect(room.recentRecords, isEmpty);
    expect(room.client.contract, 1);

    final v2 = StatusClient.fromJson(
      JsonReader(
        roomResponse(
          'abc-15',
          'GCP-101',
          records: [
            recordJson(
              'GCP-101',
              'main-display',
              'source',
              'pc',
              id: 9,
              label: 'Main Display',
              valueLabel: 'Lectern PC',
              at: t2,
            ),
            recordJson('GCP-101', 'help', 'pressed', null, id: 8, type: 'event'),
            recordJson('GCP-101', 'mic-1', 'level', 31.5, id: 7, type: 'measure', at: t0),
          ],
        ),
      ),
    );
    final source = v2.recentRecords.first;
    expect(source.name, 'Main Display');
    expect(source.value, 'pc');
    expect(source.valueLabel, 'Lectern PC');
    expect(v2.recentRecords[1].name, 'help');
    expect(v2.recentRecords[1].value, isNull);
    expect(v2.recentRecords[2].value, 31.5);
    expect(v2.recentActivity.map((a) => a.id), [9, 8, 7]);
    // Servers older than recent_records and contract leave them out.
    final olderRoom = roomResponse('abc-16', 'SCI-101')..remove('recent_records');
    (olderRoom['client']! as Map<String, Object?>).remove('contract');
    final parsed = StatusClient.fromJson(JsonReader(olderRoom));
    expect(parsed.recentRecords, isEmpty);
    expect(parsed.client.contract, 1);
    expect(ClientStatus.fromJson(JsonReader(clientJson('GCP-101', contract: 2))).contract, 2);

    final attention = StatusAttention.fromJson(
      JsonReader(attentionResponse('abc-14', [attentionJson('SCI-101', 'Projector 1')])),
    );
    final item = attention.attention.single;
    expect(item.id, 'device_disconnected/SCI-101/Projector%201');
    expect(item.facts.state, 'Disconnected');
    expect(item.facts.changes, isNull);
  });

  test('rejects malformed responses with invalidResponse', () {
    final bad = clientsResponse('abc-1', [clientJson('A')..['attention_count'] = 'one']);
    expect(
      () => StatusClients.fromJson(JsonReader(bad)),
      throwsA(isA<ApiException>().having((e) => e.kind, 'kind', ApiErrorKind.invalidResponse)),
    );
    expect(
      () => StatusClients.fromJson(JsonReader(clientsResponse('nodash', []))),
      throwsA(isA<ApiException>()),
    );
    expect(() => JsonReader([]), throwsA(isA<ApiException>()));
    final local = clientsResponse('a-1', [])..['server_time'] = '2026-11-11T00:00:00';
    expect(() => StatusClients.fromJson(JsonReader(local)), throwsA(isA<ApiException>()));
  });

  test('stream positions', () {
    expect(
      StreamPosition.tryParse('3f9a1c07b2d4-18342'),
      const StreamPosition('3f9a1c07b2d4', 18342),
    );
    expect(StreamPosition.tryParse('-1'), isNull);
    expect(StreamPosition.tryParse('abc'), isNull);
    expect(StreamPosition.tryParse('abc-x'), isNull);
    expect(const StreamPosition('a', 5).toString(), 'a-5');
  });

  test('attention items sort by kind, then newest first', () {
    AttentionItem item(String id, String kind, String opened) => AttentionItem.fromJson(
      JsonReader(
        attentionJson('R', id)
          ..['id'] = id
          ..['kind'] = kind
          ..['opened_at'] = opened,
      ),
    );
    final items = [
      item('a', AttentionKind.deviceDisconnected, t0),
      item('b', AttentionKind.roomOffline, t0),
      item('c', AttentionKind.deviceDisconnected, t2),
      item('d', 'future_kind', t2),
    ]..sort(AttentionItem.compare);
    expect(items.map((i) => i.id), ['b', 'c', 'a', 'd']);
  });
}
