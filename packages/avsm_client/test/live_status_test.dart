import 'dart:async';
import 'dart:convert';

import 'package:avsm_client/avsm_client.dart';
import 'package:test/test.dart';

import 'fixtures.dart';

/// A server the test drives by hand.
class FakeSource implements LiveStatusSource {
  Map<String, Object?> Function() clients = () => clientsResponse('s1-10', []);
  Map<String, Object?> Function() attention = () => attentionResponse('s1-10', []);
  final Map<String, Completer<Map<String, Object?>>> rooms = {};
  Object? streamError;
  final List<String?> opened = [];
  final List<StreamController<SseFrame>> streams = [];
  int snapshotLoads = 0;

  @override
  Future<StatusClients> statusClients() async {
    snapshotLoads++;
    return StatusClients.fromJson(JsonReader(clients()));
  }

  @override
  Future<StatusAttention> statusAttention() async =>
      StatusAttention.fromJson(JsonReader(attention()));

  @override
  Future<StatusClient> statusClient(String name) async =>
      StatusClient.fromJson(JsonReader(await (rooms[name] = Completer()).future));

  @override
  Future<LiveStreamConnection> openStream({String? lastEventId}) async {
    opened.add(lastEventId);
    final error = streamError;
    if (error != null) throw error;
    final c = StreamController<SseFrame>();
    streams.add(c);
    return LiveStreamConnection(c.stream, () => c.close());
  }

  void send(String id, String type, Object data) =>
      streams.last.add(SseEvent(id: id, type: type, data: jsonEncode(data)));
}

Future<void> settle() => Future<void>.delayed(const Duration(milliseconds: 20));

LiveStatusSync sync(FakeSource source, {Duration silence = const Duration(seconds: 30)}) =>
    LiveStatusSync(
      source,
      silenceLimit: silence,
      retryDelay: (_) => const Duration(milliseconds: 5),
    );

void main() {
  test('loads the snapshots and follows the stream from the earliest one', () async {
    final source = FakeSource()
      ..clients = (() => clientsResponse('s1-12', [clientJson('SCI-101')]))
      ..attention = (() => attentionResponse('s1-10', []));
    final live = sync(source);
    var notified = 0;
    live.changes.listen((_) => notified++);
    await live.start();
    await settle();
    expect(live.loaded, isTrue);
    expect(live.link, LinkState.live);
    expect(source.opened, ['s1-10']);

    // s1-11 is older than the rooms snapshot (s1-12) but newer than the
    // attention snapshot (s1-10).
    source.send('s1-11', 'client', clientJson('SCI-101', presence: 'offline'));
    source.send('s1-11', 'attention', {
      'op': 'opened',
      'item': attentionJson('SCI-101', 'Projector 1'),
    });
    await settle();
    expect(live.clients['SCI-101']!.presence.state, 'online');
    expect(live.attention.keys, ['device_disconnected/SCI-101/Projector%201']);

    source.send('s1-13', 'client', clientJson('SCI-101', disconnected: 1, attention: 1));
    source.send('s1-14', 'event', eventJson('SCI-101', 'Projector 1', 'Disconnected'));
    source.send('s1-15', 'monitor', monitorJson('reconnecting'));
    await settle();
    expect(live.clients['SCI-101']!.devices.disconnected, 1);
    expect((live.feed.single as LiveEvent).action, 'Disconnected');
    expect(live.monitor!.state, 'reconnecting');
    expect(notified, greaterThan(0));

    source.send('s1-16', 'attention', {
      'op': 'closed',
      'item': attentionJson('SCI-101', 'Projector 1'),
    });
    await settle();
    expect(live.attention, isEmpty);
    await live.dispose();
    expect(live.link, LinkState.stopped);
  });

  test('a room detail that arrives after newer messages catches up', () async {
    final source = FakeSource();
    final live = sync(source);
    await live.start();
    await settle();
    final opening = live.openRoom('SCI-101');
    await settle();
    expect(live.room('SCI-101')!.loading, isTrue);

    source.send('s1-11', 'device', {
      'clientname': 'SCI-101',
      'device': deviceJson('Projector 1', 'Connected'),
    });
    source.send('s1-12', 'device', {
      'clientname': 'SCI-101',
      'device': deviceJson('Projector 1', 'Disconnected'),
    });
    source.send('s1-13', 'event', eventJson('SCI-101', 'Projector 1', 'Disconnected', id: 9));
    source.send('s1-14', 'device', {
      'clientname': 'SCI-101',
      'device': deviceJson('Old', 'Connected'),
      'removed': true,
    });
    await settle();
    // The snapshot was taken at s1-11: it has Connected and the Old device.
    source.rooms['SCI-101']!.complete(
      roomResponse(
        's1-11',
        'SCI-101',
        devices: [deviceJson('Projector 1', 'Connected'), deviceJson('Old', 'Connected')],
        events: [eventJson('SCI-101', 'Projector 1', 'Connected', id: 8)],
      ),
    );
    final detail = await opening;
    expect(detail.loading, isFalse);
    expect(detail.devices.keys, ['Projector 1']);
    expect(detail.devices['Projector 1']!.connection!.state, 'Disconnected');
    expect(detail.events.map((e) => e.id), [9, 8]);

    live.closeRoom('SCI-101');
    expect(live.room('SCI-101'), isNull);
    await live.dispose();
  });

  test('records from contract 2 rooms join the feed and the room detail', () async {
    final source = FakeSource();
    final live = sync(source);
    await live.start();
    await settle();
    final opening = live.openRoom('GCP-101');
    await settle();
    source.rooms['GCP-101']!.complete(
      roomResponse(
        's1-10',
        'GCP-101',
        records: [recordJson('GCP-101', 'help', 'pressed', null, id: 4, type: 'event')],
      ),
    );
    final detail = await opening;
    source.send(
      's1-11',
      'record',
      recordJson('GCP-101', 'projector', 'comms', 'offline', id: 5, label: 'Projector'),
    );
    source.send('s1-12', 'event', eventJson('SCI-101', 'Projector 1', 'Disconnected', id: 9));
    await settle();
    expect(live.feed.map((a) => a.clientName), ['SCI-101', 'GCP-101']);
    final record = live.feed.last as LiveRecord;
    expect(record.name, 'Projector');
    expect(record.value, 'offline');
    expect(detail.events.map((e) => e.id), [5, 4]);
    expect(detail.events.first, isA<LiveRecord>());
    await live.dispose();
  });

  test('reconnects with the last ID it received', () async {
    final source = FakeSource();
    final live = sync(source);
    await live.start();
    await settle();
    source.send('s1-11', 'event', eventJson('A', 'Btn', 'Trace'));
    await settle();
    await source.streams.last.close();
    await settle();
    expect(source.opened, ['s1-10', 's1-11']);
    expect(live.link, LinkState.live);
    expect(source.snapshotLoads, 1);
    await live.dispose();
  });

  test('a reset loads the snapshots again', () async {
    final source = FakeSource();
    final live = sync(source);
    await live.start();
    await settle();
    // The server restarted: new instance, and the rooms changed.
    source.clients = () => clientsResponse('s2-3', [clientJson('NEW-1')]);
    source.attention = () => attentionResponse('s2-3', []);
    source.send('s2-3', 'reset', {'reason': 'resume_unavailable'});
    await settle();
    expect(source.snapshotLoads, 2);
    expect(live.clients.keys, ['NEW-1']);
    source.send('s2-4', 'client', clientJson('NEW-1', presence: 'offline'));
    await settle();
    expect(live.clients['NEW-1']!.presence.state, 'offline');
    await live.dispose();
  });

  test('a silent stream is treated as lost', () async {
    final source = FakeSource();
    final live = sync(source, silence: const Duration(milliseconds: 50));
    await live.start();
    await Future<void>.delayed(const Duration(milliseconds: 150));
    expect(source.opened.length, greaterThanOrEqualTo(2));
    await live.dispose();
  });

  test('stops when the session has ended', () async {
    final source = FakeSource();
    final live = sync(source);
    await live.start();
    await settle();
    source.streamError = const ApiException(
      ApiErrorKind.unauthorized,
      'signed out',
      statusCode: 401,
    );
    await source.streams.last.close();
    await settle();
    expect(live.link, LinkState.signedOut);
    expect(live.error!.statusCode, 401);
    final tries = source.opened.length;
    await settle();
    expect(source.opened.length, tries);
    await live.dispose();
  });

  test('retries the first load after a transient failure', () async {
    final source = FakeSource();
    var failures = 1;
    source.clients = () {
      if (failures-- > 0) {
        throw const ApiException(ApiErrorKind.unavailable, 'starting', statusCode: 503);
      }
      return clientsResponse('s1-10', [clientJson('A')]);
    };
    final live = sync(source);
    await live.start();
    expect(live.loaded, isTrue);
    expect(live.clients.keys, ['A']);
    await live.dispose();
  });
}
