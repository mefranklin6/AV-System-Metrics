// Keeps the live status of every room current: loads the snapshot
// endpoints, then applies the live stream from the snapshots' position.
//
// Every snapshot carries a stream position. A stream message changes a
// piece of state only when it is newer than the snapshot that piece came
// from, so snapshots and messages can arrive in any order. Recent messages
// are kept, so a snapshot that arrives after newer messages catches up.

import 'dart:async';
import 'dart:collection';
import 'dart:convert';

import 'errors.dart';
import 'models.dart';
import 'sse.dart';

/// What [LiveStatusSync] needs from the server ([AvsmClient] implements it).
abstract interface class LiveStatusSource {
  Future<StatusClients> statusClients();
  Future<StatusAttention> statusAttention();
  Future<StatusClient> statusClient(String clientName);
  Future<LiveStreamConnection> openStream({String? lastEventId});
}

/// An open live stream.
class LiveStreamConnection {
  LiveStreamConnection(this.frames, this._close);

  final Stream<SseFrame> frames;
  final void Function() _close;

  /// Ends the connection; [frames] then ends or reports an error.
  void close() => _close();
}

/// The connection to the server, for the app's freshness indicator.
enum LinkState {
  /// Loading the first snapshot.
  connecting,

  /// Following the live stream.
  live,

  /// The stream was lost; trying again.
  reconnecting,

  /// The session ended or the token is no longer valid.
  signedOut,

  /// [LiveStatusSync.dispose] was called.
  stopped,
}

/// One room's detail, kept current while it is open.
class RoomDetail {
  RoomDetail(this.name);

  final String name;
  bool loading = true;
  ApiException? error;

  /// The room's status from the detail snapshot. [LiveStatusSync.clients]
  /// has the newest; this is for rooms not in that list.
  ClientStatus? client;
  final Map<String, DeviceStatus> devices = SplayTreeMap();

  /// Events and records, newest first, at most [maxEvents].
  final List<Activity> events = [];
  static const int maxEvents = 100;

  StreamPosition? _position;
}

/// One stream message.
class _Message {
  _Message(this.position, this.type, this.data);
  final StreamPosition position;
  final String type;
  final JsonReader data;
}

class LiveStatusSync {
  LiveStatusSync(
    this.source, {
    this.silenceLimit = const Duration(seconds: 30),
    this.maxFeed = 500,
    this.maxBuffered = 5000,
    Duration Function(int attempt)? retryDelay,
    DateTime Function()? now,
  }) : _retryDelay = retryDelay ?? _defaultRetryDelay,
       _now = now ?? DateTime.now;

  final LiveStatusSource source;

  /// A stream with no message or keep-alive comment for this long is
  /// treated as lost. The server sends a comment every 15 seconds.
  final Duration silenceLimit;

  /// Events kept in [feed].
  final int maxFeed;

  /// Stream messages kept so late snapshots can catch up.
  final int maxBuffered;

  final Duration Function(int attempt) _retryDelay;
  final DateTime Function() _now;

  static Duration _defaultRetryDelay(int attempt) =>
      Duration(seconds: [1, 2, 5, 10, 20, 30][attempt.clamp(0, 5)]);

  // ------------------------------------------------------------ state

  final Map<String, ClientStatus> _clients = SplayTreeMap();
  final Map<String, AttentionItem> _attention = {};
  final Map<String, RoomDetail> _rooms = {};
  final List<Activity> _feed = [];

  /// Every room by name, in code point order.
  Map<String, ClientStatus> get clients => UnmodifiableMapView(_clients);

  /// Open attention items by id.
  Map<String, AttentionItem> get attention => UnmodifiableMapView(_attention);

  /// Events and records received on the stream since it opened, newest
  /// first.
  List<Activity> get feed => UnmodifiableListView(_feed);

  MonitorInfo? get monitor => _monitor;
  MonitorInfo? _monitor;

  LinkState get link => _link;
  LinkState _link = LinkState.connecting;

  /// True once the first snapshot has loaded.
  bool get loaded => _loaded;
  bool _loaded = false;

  /// The latest failure, cleared when the link is live again.
  ApiException? get error => _error;
  ApiException? _error;

  /// When anything (a message or a keep-alive) last arrived.
  DateTime? get lastHeardAt => _lastHeardAt;
  DateTime? _lastHeardAt;

  RoomDetail? room(String name) => _rooms[name];

  /// Fires after state changes, at most once per microtask.
  Stream<void> get changes => _changes.stream;
  final StreamController<void> _changes = StreamController<void>.broadcast(sync: true);

  // ------------------------------------------------------------ positions

  StreamPosition? _clientsAt;
  StreamPosition? _attentionAt;
  StreamPosition? _monitorAt;
  StreamPosition? _feedAt;
  String? _streamInstance;
  String? _lastId;
  int _lastSequence = -1;
  final ListQueue<_Message> _buffer = ListQueue();

  // ------------------------------------------------------------ control

  bool _started = false;
  bool _disposed = false;
  LiveStreamConnection? _connection;
  Timer? _silence;
  Future<void>? _reloading;
  bool _reloadAgain = false;

  /// Loads the snapshots and starts following the stream.
  Future<void> start() async {
    if (_started) return;
    _started = true;
    for (var attempt = 0; !_disposed; attempt++) {
      try {
        await _loadOverview();
        break;
      } on ApiException catch (e) {
        if (_stopFor(e)) return;
        await _wait(e, attempt);
      }
    }
    if (_disposed) return;
    _loaded = true;
    _changed();
    unawaited(_follow());
  }

  /// Loads a room's detail and keeps it current until [closeRoom].
  Future<RoomDetail> openRoom(String name) async {
    final detail = _rooms.putIfAbsent(name, () => RoomDetail(name));
    await _loadRoom(detail);
    return detail;
  }

  void closeRoom(String name) {
    _rooms.remove(name);
  }

  /// Loads every snapshot again, for a person's "refresh".
  Future<void> reload() => _reloadAll();

  Future<void> dispose() async {
    if (_disposed) return;
    _disposed = true;
    _silence?.cancel();
    _connection?.close();
    _setLink(LinkState.stopped);
    await _changes.close();
  }

  // ------------------------------------------------------------ loading

  Future<void> _loadOverview() async {
    // The two snapshots can come from different server starts if it
    // restarted in between; load again until they match.
    for (var tries = 0; ; tries++) {
      // Both requests run at once; ignore() keeps a failure of the second
      // from being reported as unhandled when the first one fails.
      final attentionRequest = source.statusAttention()..ignore();
      final clients = await source.statusClients();
      final attention = await attentionRequest;
      if (clients.position.sameInstance(attention.position) || tries >= 2) {
        _setClients(clients);
        _setAttention(attention);
        return;
      }
    }
  }

  void _setClients(StatusClients s) {
    _clients
      ..clear()
      ..addEntries(s.clients.map((c) => MapEntry(c.clientName, c)));
    _clientsAt = s.position;
    _setMonitor(s.monitor, s.position);
    _catchUp(s.position);
  }

  void _setAttention(StatusAttention s) {
    _attention
      ..clear()
      ..addEntries(s.attention.map((a) => MapEntry(a.id, a)));
    _attentionAt = s.position;
    _setMonitor(s.monitor, s.position);
    _catchUp(s.position);
  }

  void _setMonitor(MonitorInfo m, StreamPosition at) {
    final current = _monitorAt;
    if (current == null || !current.sameInstance(at) || at.sequence >= current.sequence) {
      _monitor = m;
      _monitorAt = at;
    }
  }

  Future<void> _loadRoom(RoomDetail detail) async {
    detail.loading = true;
    _changed();
    try {
      final s = await source.statusClient(detail.name);
      if (_rooms[detail.name] != detail) return;
      detail
        ..client = s.client
        ..error = null
        .._position = s.position;
      detail.devices
        ..clear()
        ..addEntries(s.devices.map((d) => MapEntry(d.name, d)));
      detail.events
        ..clear()
        ..addAll(s.recentActivity.take(RoomDetail.maxEvents));
      _setMonitor(s.monitor, s.position);
      _catchUp(s.position);
    } on ApiException catch (e) {
      detail.error = e;
      _stopFor(e);
    } finally {
      detail.loading = false;
      _changed();
    }
  }

  /// Applies buffered messages newer than a snapshot taken at [at]. Each
  /// piece of state ignores messages it already contains, so replaying is
  /// safe. When the buffer no longer reaches back to [at], reload.
  void _catchUp(StreamPosition at) {
    if (_streamInstance != at.instance || _lastSequence <= at.sequence) return;
    if (_buffer.isEmpty || _buffer.first.position.sequence > at.sequence + 1) {
      unawaited(_reloadAll());
      return;
    }
    for (final m in _buffer) {
      if (m.position.sequence > at.sequence) _apply(m);
    }
  }

  Future<void> _reloadAll() {
    if (_reloading != null) {
      _reloadAgain = true;
      return _reloading!;
    }
    return _reloading = () async {
      try {
        do {
          _reloadAgain = false;
          for (var attempt = 0; !_disposed; attempt++) {
            try {
              await _loadOverview();
              await Future.wait(_rooms.values.toList().map(_loadRoom));
              break;
            } on ApiException catch (e) {
              if (_stopFor(e)) return;
              await _wait(e, attempt);
            }
          }
          _changed();
        } while (_reloadAgain && !_disposed);
      } finally {
        _reloading = null;
      }
    }();
  }

  // ------------------------------------------------------------ the stream

  Future<void> _follow() async {
    var attempt = 0;
    while (!_disposed) {
      try {
        final from = _lastId ?? _earliestSnapshot();
        final connection = await source.openStream(lastEventId: from);
        if (_disposed) {
          connection.close();
          return;
        }
        _connection = connection;
        attempt = 0;
        _error = null;
        _heard();
        _setLink(LinkState.live);
        try {
          await for (final frame in connection.frames) {
            _heard();
            if (frame is SseEvent) _onEvent(frame);
          }
        } catch (_) {
          // Closed by the silence timer, or the network dropped.
        } finally {
          _silence?.cancel();
          connection.close();
          _connection = null;
        }
        if (_disposed) return;
        _setLink(LinkState.reconnecting);
        await Future<void>.delayed(_retryDelay(attempt++));
      } on ApiException catch (e) {
        if (_stopFor(e)) return;
        _setLink(LinkState.reconnecting);
        await _wait(e, attempt++);
      }
    }
  }

  String? _earliestSnapshot() {
    final a = _clientsAt, b = _attentionAt;
    if (a == null) return b?.toString();
    if (b == null || !a.sameInstance(b)) return a.toString();
    return (a.sequence <= b.sequence ? a : b).toString();
  }

  void _heard() {
    _lastHeardAt = _now();
    _silence?.cancel();
    _silence = Timer(silenceLimit, () => _connection?.close());
  }

  void _onEvent(SseEvent e) {
    final position = StreamPosition.tryParse(e.id);
    if (position == null) return;
    if (position.instance != _streamInstance) {
      // The server restarted: its first message is a reset.
      _streamInstance = position.instance;
      _buffer.clear();
      _lastSequence = -1;
    }
    _lastId = e.id;
    _lastSequence = position.sequence;
    if (e.type == 'reset') {
      unawaited(_reloadAll());
      _changed();
      return;
    }
    final JsonReader data;
    try {
      data = JsonReader(jsonDecode(e.data), e.type);
    } on Object {
      return;
    }
    final message = _Message(position, e.type, data);
    _buffer.add(message);
    while (_buffer.length > maxBuffered) {
      _buffer.removeFirst();
    }
    try {
      _apply(message);
    } on ApiException {
      // A message this version cannot read; the next snapshot corrects it.
    }
    _changed();
  }

  static bool _newer(StreamPosition? at, StreamPosition m) =>
      at != null && at.instance == m.instance && m.sequence > at.sequence;

  void _apply(_Message m) {
    switch (m.type) {
      case 'monitor':
        if (_newer(_monitorAt, m.position)) {
          _monitor = MonitorInfo.fromJson(m.data);
          _monitorAt = m.position;
        }
      case 'client':
        if (_newer(_clientsAt, m.position)) {
          final c = ClientStatus.fromJson(m.data);
          _clients[c.clientName] = c;
        }
      case 'attention':
        if (_newer(_attentionAt, m.position)) {
          final item = AttentionItem.fromJson(m.data.object('item'));
          if (m.data.string('op') == 'closed') {
            _attention.remove(item.id);
          } else {
            _attention[item.id] = item;
          }
        }
      case 'device':
        final detail = _rooms[m.data.string('clientname')];
        if (detail != null && _newer(detail._position, m.position)) {
          final device = DeviceStatus.fromJson(m.data.object('device'));
          if (m.data.has('removed') && m.data.boolean('removed')) {
            detail.devices.remove(device.name);
          } else {
            detail.devices[device.name] = device;
          }
        }
      case 'event' || 'record':
        final Activity event = m.type == 'event'
            ? LiveEvent.fromJson(m.data)
            : LiveRecord.fromJson(m.data);
        final feedAt = _feedAt;
        if (feedAt == null || _newer(feedAt, m.position) || !feedAt.sameInstance(m.position)) {
          _feedAt = m.position;
          _feed.insert(0, event);
          if (_feed.length > maxFeed) _feed.removeRange(maxFeed, _feed.length);
        }
        final detail = _rooms[event.clientName];
        if (detail != null && _newer(detail._position, m.position)) {
          detail.events.insert(0, event);
          if (detail.events.length > RoomDetail.maxEvents) {
            detail.events.removeRange(RoomDetail.maxEvents, detail.events.length);
          }
        }
    }
  }

  // ------------------------------------------------------------ helpers

  /// Stops for a failure only signing in again can fix.
  bool _stopFor(ApiException e) {
    _error = e;
    if (e.needsSignIn) {
      _silence?.cancel();
      _connection?.close();
      _setLink(LinkState.signedOut);
      return true;
    }
    _changed();
    return false;
  }

  Future<void> _wait(ApiException e, int attempt) {
    final retryAfter = e.retryAfter;
    final delay = retryAfter != null && retryAfter > Duration.zero
        ? retryAfter
        : _retryDelay(attempt);
    return Future<void>.delayed(delay);
  }

  void _setLink(LinkState state) {
    if (_link == state) return;
    if (_link == LinkState.stopped) return;
    _link = state;
    _changed();
  }

  bool _notifyScheduled = false;

  void _changed() {
    if (_notifyScheduled || _changes.isClosed) return;
    _notifyScheduled = true;
    scheduleMicrotask(() {
      _notifyScheduled = false;
      if (!_changes.isClosed) _changes.add(null);
    });
  }
}
