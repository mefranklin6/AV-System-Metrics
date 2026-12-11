import 'package:avsm_client/avsm_client.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:monitoring_dashboard_app/state/live_state.dart';

import '../helpers.dart';

Future<void> settle() => Future<void>.delayed(const Duration(milliseconds: 20));

void main() {
  test('pausing freezes what is shown and counts waiting updates', () async {
    final source = FakeSource();
    final live = LiveState(LiveStatusSync(source), announceEvery: const Duration(milliseconds: 50));
    final announced = <String>[];
    live.announcer = announced.add;
    await live.start();
    await settle();
    expect(live.clients.length, 3);
    expect(live.attention.first.kind, 'room_offline');

    live.pause();
    source.send('client', clientJson('HOLT_155', presence: 'offline'));
    await settle();
    expect(live.clients['HOLT_155']!.presence.state, 'online');
    expect(live.waiting, 1);
    await Future<void>.delayed(const Duration(milliseconds: 80));
    expect(announced, isEmpty, reason: 'nothing is announced while paused');

    live.resume();
    expect(live.clients['HOLT_155']!.presence.state, 'offline');
    expect(live.waiting, 0);
    await Future<void>.delayed(const Duration(milliseconds: 80));
    expect(announced, ['1 room went offline.']);
    live.dispose();
  });

  test('announcements are batched', () async {
    final source = FakeSource();
    final live = LiveState(
      LiveStatusSync(source),
      announceEvery: const Duration(milliseconds: 100),
    );
    final announced = <String>[];
    live.announcer = announced.add;
    await live.start();
    await settle();
    source.send('attention', {'op': 'opened', 'item': offlineItem('HOLT_155')});
    source.send('attention', {'op': 'opened', 'item': repeatedlyOfflineItem('HOLT_155')});
    source.send('attention', {'op': 'closed', 'item': offlineItem('LIB-210')});
    await Future<void>.delayed(const Duration(milliseconds: 150));
    expect(announced, ['2 attention items opened. 1 attention item closed.']);

    live.announceChanges = false;
    source.send('attention', {'op': 'closed', 'item': offlineItem('HOLT_155')});
    await Future<void>.delayed(const Duration(milliseconds: 150));
    expect(announced, hasLength(1));
    live.dispose();
  });

  test('open rooms are kept current', () async {
    final source = FakeSource();
    final live = LiveState(LiveStatusSync(source));
    await live.start();
    await settle();
    await live.openRoom('SCI-101');
    expect(live.room('SCI-101')!.devices.map((d) => d.name), ['Display 2', 'Projector 1']);
    source.send('device', {
      'clientname': 'SCI-101',
      'device': deviceJson('Projector 1', 'Connected'),
    });
    await settle();
    expect(live.room('SCI-101')!.devices.last.connection!.state, 'Connected');
    live.closeRoom('SCI-101');
    expect(live.room('SCI-101'), isNull);
    live.dispose();
  });
}
