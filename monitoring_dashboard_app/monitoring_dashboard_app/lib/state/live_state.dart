import 'dart:async';

import 'package:avsm_client/avsm_client.dart';
import 'package:flutter/foundation.dart';

import '../status/view.dart';

/// One open room's detail, as shown.
class RoomView {
  RoomView(RoomDetail d, ClientStatus? latest)
    : name = d.name,
      loading = d.loading,
      error = d.error,
      client = latest ?? d.client,
      devices = d.devices.values.toList(),
      events = List.of(d.events);

  final String name;
  final bool loading;
  final ApiException? error;
  final ClientStatus? client;
  final List<DeviceStatus> devices;
  final List<LiveEvent> events;
}

/// What the screens show: the live status from [sync], frozen while the
/// person has paused updates (WCAG 2.2.2), plus batched screen reader
/// announcements of what changed.
class LiveState extends ChangeNotifier {
  LiveState(this.sync, {this.announceEvery = const Duration(seconds: 10)}) {
    _subscription = sync.changes.listen((_) => _onChange());
    _announceTimer = Timer.periodic(announceEvery, (_) => _flushAnnouncement());
    _refresh();
  }

  final LiveStatusSync sync;
  final Duration announceEvery;

  /// Called with a short summary of changes, at most every [announceEvery].
  void Function(String message)? announcer;
  bool announceChanges = true;

  late final StreamSubscription<void> _subscription;
  late final Timer _announceTimer;

  Map<String, ClientStatus> clients = const {};
  List<AttentionItem> attention = const [];
  List<LiveEvent> feed = const [];
  MonitorInfo? monitor;
  final Map<String, RoomView> _rooms = {};
  final Set<String> _opened = {};

  /// Whether the server's state has loaded.
  bool get loaded => sync.loaded;
  LinkState get link => sync.link;
  ApiException? get error => sync.error;
  DateTime? get lastHeardAt => sync.lastHeardAt;

  bool get paused => _paused;
  bool _paused = false;
  DateTime? _pausedAt;
  DateTime? get pausedAt => _pausedAt;

  /// Updates received while paused.
  int get waiting => _waiting;
  int _waiting = 0;

  ChangeSummary _pending = ChangeSummary();

  Future<void> start() => sync.start();

  void pause() {
    if (_paused) return;
    _paused = true;
    _pausedAt = DateTime.now();
    _waiting = 0;
    notifyListeners();
  }

  void resume() {
    if (!_paused) return;
    _paused = false;
    _pausedAt = null;
    _waiting = 0;
    _refresh();
    notifyListeners();
  }

  RoomView? room(String name) => _rooms[name];

  /// Starts following a room. Safe to call while widgets build: it
  /// notifies listeners later.
  Future<void> openRoom(String name) async {
    _opened.add(name);
    final opening = sync.openRoom(name);
    // While paused only the room views change, so the lists stay frozen.
    _paused ? _refreshRooms() : _refresh();
    scheduleMicrotask(_notify);
    await opening;
    _paused ? _refreshRooms() : _refresh();
    _notify();
  }

  bool _disposed = false;

  void _notify() {
    if (!_disposed) notifyListeners();
  }

  void closeRoom(String name) {
    _opened.remove(name);
    sync.closeRoom(name);
    _rooms.remove(name);
  }

  Future<void> reload() => sync.reload();

  void _onChange() {
    if (_paused) {
      _waiting++;
    } else {
      _refresh();
    }
    _notify();
  }

  void _refresh() {
    final before = clients;
    final beforeIds = {for (final a in attention) a.id};
    final hadData = before.isNotEmpty || beforeIds.isNotEmpty;
    clients = Map.of(sync.clients);
    attention = sync.attention.values.toList()..sort(AttentionItem.compare);
    feed = List.of(sync.feed);
    monitor = sync.monitor;
    _refreshRooms();
    if (hadData && sync.loaded) {
      _pending.add(before, clients, beforeIds, {for (final a in attention) a.id});
    }
  }

  void _refreshRooms() {
    _rooms.clear();
    for (final name in _opened) {
      final d = sync.room(name);
      if (d != null) _rooms[name] = RoomView(d, clients[name]);
    }
  }

  void _flushAnnouncement() {
    if (_pending.isEmpty) return;
    final text = _pending.describe();
    _pending = ChangeSummary();
    if (announceChanges && !_paused) announcer?.call(text);
  }

  @override
  void dispose() {
    _disposed = true;
    _subscription.cancel();
    _announceTimer.cancel();
    sync.dispose();
    super.dispose();
  }
}
