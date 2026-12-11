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
    expect(c.devices.disconnected, 1);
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
