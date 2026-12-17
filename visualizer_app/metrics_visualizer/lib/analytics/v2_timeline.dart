/// Reads contract v2 records into the analytics timeline.
///
/// The engine works on [ClassifiedEvent]s: a timeline entry with its
/// meaning. v1 events get their meaning from [MetricClassifier], which
/// applies the Event recognition settings to metric and action text. v2
/// records say what they mean, so this file maps them directly, following
/// "What the data means" in Ingest_Contract_v2.md:
///
/// * A new run is a program start ([LifecycleKind.programStart]) and ends
///   every state of the previous run.
/// * `room` `power`: a change from `off`, `cooling` or unknown to `warming`
///   or `on` is a system power-on, and from `warming` or `on` to `cooling` or
///   `off` a power-off. `warming` followed by `on` marks the end of start-up
///   and `cooling` followed by `off` the end of shut-down, like v1's
///   startup- and shutdown-complete traces. The record's `cause` is the
///   reason.
/// * A device's `power` starts and ends its use the same way.
/// * `comms` is a connection change.
/// * `source` on the run's main output is a source selection; `none` ends
///   the source on screen. A `cause` of `user` or `remote` is a person's
///   choice; any other cause is automatic. Other outputs are not analysed,
///   as v1 had only the main display.
/// * `mute`, `level` and `sharing` (`true`) are mutes, volume levels and
///   shares.
/// * Control events are uses of the control. The control's `role` decides
///   help, navigation and repeat; without a role, the Event recognition
///   patterns are applied to its label, so v1 and v2 rooms are judged
///   alike.
///
/// `page`, `occupancy`, `fault`, measures and `x-` extensions are kept in
/// the dataset but not analysed.
library;

import '../data/models.dart';
import 'classifier.dart';

/// Builds one room's v2 timeline. [records] are the room's records in time
/// order and [runs] its runs (for the manifests). Run starts are added as
/// program-start entries.
List<ClassifiedEvent> classifyV2Room(
  List<V2Record> records,
  List<V2Run> runs,
  MetricClassifier classifier,
) => _V2Mapper(runs, classifier).map(records);

PowerSource _powerSourceOf(String? cause) => switch (cause) {
  'user' => PowerSource.user,
  'schedule' => PowerSource.scheduled,
  'inactivity' => PowerSource.inactivity,
  'remote' => PowerSource.remote,
  'restore' => PowerSource.restore,
  null => PowerSource.unknown,
  _ => PowerSource.other,
};

String? _reasonOf(String? cause) =>
    cause == null || cause.isEmpty ? null : cause[0].toUpperCase() + cause.substring(1);

bool _isOn(Object? v) => v == 'on' || v == 'warming';
bool _isOff(Object? v) => v == 'off' || v == 'cooling';

final _trailingNumber = RegExp(r'(\d+)\s*$');

class _V2Mapper {
  _V2Mapper(List<V2Run> runs, this.classifier)
    : _runs = {for (final r in runs) r.run: r},
      _subjects = {
        for (final r in runs) r.run: {for (final s in r.subjects) s.id: s},
      };

  final MetricClassifier classifier;
  final Map<String, V2Run> _runs;
  final Map<String, Map<String, V2Subject>> _subjects;

  // State of the current run.
  String? _run;
  Object? _roomPower;
  final Map<String, Object?> _devicePower = {};
  String? _sourceKey;
  final Map<String, ClassifiedMetric> _cache = {};
  final Set<String> _seenRuns = {};

  List<ClassifiedEvent> map(List<V2Record> records) {
    final out = <ClassifiedEvent>[];
    for (final r in records) {
      if (r.run != _run) {
        // A record of an earlier run that sorts after a later run's start
        // (a processor clock moved back) cannot reopen that run.
        if (!_seenRuns.add(r.run)) continue;
        _startRun(r, out);
      }
      final meaning = _meaning(r);
      if (meaning != null) out.add(ClassifiedEvent(r, meaning));
    }
    return out;
  }

  /// A new run: a program start, at the run's start time when the server
  /// knows it (never after its first record), and no states yet.
  void _startRun(V2Record first, List<ClassifiedEvent> out) {
    _run = first.run;
    _roomPower = null;
    _devicePower.clear();
    _sourceKey = null;
    final run = _runs[first.run];
    final started = run?.startedAt;
    final at = started != null && started.isBefore(first.at) ? started : first.at;
    out.add(
      ClassifiedEvent(
        V2RunStart(clientName: first.clientName, timestamp: at, run: first.run, agent: run?.agent),
        const ClassifiedMetric.v2(category: EventCategory.lifecycle, lifecycle: LifecycleKind.programStart),
      ),
    );
  }

  V2Subject? _subject(V2Record r) => r.subject == null ? null : _subjects[r.run]?[r.subject];

  String _label(V2Record r) => r.label ?? r.subject ?? '';

  ClassifiedMetric? _meaning(V2Record r) {
    final key = r.key;
    if (key == null) return null;
    if (r.type == 'event') return _control(r, key);
    if (r.type != 'state') return null;
    switch (key) {
      case 'power':
        return r.subject == 'room' ? _roomPowerChange(r) : _devicePowerChange(r);
      case 'comms':
        if (r.value != 'online' && r.value != 'offline') return null;
        final target = _label(r);
        final connected = r.value == 'online';
        return _cached(
          'comms|$target|$connected',
          () => ClassifiedMetric.v2(
            category: EventCategory.connection,
            connected: connected,
            connectionTarget: target,
          ),
        );
      case 'source':
        return _sourceChange(r);
      case 'mute':
        if (r.value is! bool) return null;
        final on = r.value == true;
        final name = _label(r);
        return _cached(
          'mute|$name|$on',
          () => ClassifiedMetric.v2(
            category: EventCategory.mute,
            phase: on ? EventPhase.started : EventPhase.stopped,
            muteName: name,
          ),
        );
      case 'level':
        final v = r.value;
        if (v is! num) return null;
        final level = v.round().clamp(0, 100);
        final name = _label(r);
        return _cached(
          'level|$name|$level|${r.db}',
          () => ClassifiedMetric.v2(
            category: EventCategory.volume,
            volumeLevel: level,
            volumeDb: r.db,
            volumeName: name,
          ),
        );
      case 'sharing':
        if (r.value != true) return null;
        final station = _label(r);
        return _cached(
          'share|$station',
          () => ClassifiedMetric.v2(category: EventCategory.share, shareStation: station),
        );
    }
    return null;
  }

  ClassifiedMetric? _roomPowerChange(V2Record r) {
    final before = _roomPower, now = r.value;
    if (!_isOn(now) && !_isOff(now)) return null;
    _roomPower = now;
    if (_isOn(now) && !_isOn(before)) {
      final source = _powerSourceOf(r.cause);
      return _cached(
        'sys|on|${r.cause}',
        () => ClassifiedMetric.v2(
          category: EventCategory.systemPower,
          phase: EventPhase.started,
          powerSource: source,
          powerReason: _reasonOf(r.cause),
        ),
      );
    }
    if (_isOff(now) && _isOn(before)) {
      final source = _powerSourceOf(r.cause);
      return _cached(
        'sys|off|${r.cause}',
        () => ClassifiedMetric.v2(
          category: EventCategory.systemPower,
          phase: EventPhase.stopped,
          powerSource: source,
          powerReason: _reasonOf(r.cause),
        ),
      );
    }
    if (before == 'warming' && now == 'on') {
      return const ClassifiedMetric.v2(
        category: EventCategory.lifecycle,
        lifecycle: LifecycleKind.startupComplete,
      );
    }
    if (before == 'cooling' && now == 'off') {
      return const ClassifiedMetric.v2(
        category: EventCategory.lifecycle,
        lifecycle: LifecycleKind.shutdownComplete,
      );
    }
    return null; // the same state again, or off at start-up
  }

  ClassifiedMetric? _devicePowerChange(V2Record r) {
    final id = r.subject;
    if (id == null) return null;
    final before = _devicePower[id], now = r.value;
    if (!_isOn(now) && !_isOff(now)) return null;
    _devicePower[id] = now;
    final EventPhase phase;
    if (_isOn(now) && !_isOn(before)) {
      phase = EventPhase.started;
    } else if (_isOff(now) && _isOn(before)) {
      phase = EventPhase.stopped;
    } else {
      return null;
    }
    final label = _label(r);
    final type = _subject(r)?.extra['type'];
    return _cached('dev|$label|$type|${phase.name}', () {
      // The manifest's type, else what the Event recognition settings read
      // from the label, else the label itself.
      final fromLabel = classifier.classify(label, 'Started');
      final deviceType = type is String && type != 'other' && !type.startsWith('x-')
          ? type.replaceAll('-', ' ').toUpperCase()
          : fromLabel.category == EventCategory.device
          ? fromLabel.deviceType
          : label.replaceAll(_trailingNumber, '').trim().toUpperCase();
      final number = fromLabel.deviceNumber ?? int.tryParse(_trailingNumber.firstMatch(label)?.group(1) ?? '');
      return ClassifiedMetric.v2(
        category: EventCategory.device,
        phase: phase,
        deviceId: label,
        deviceType: deviceType,
        deviceNumber: number,
      );
    });
  }

  ClassifiedMetric? _sourceChange(V2Record r) {
    final output = _subject(r);
    if (output == null || !output.main) return null;
    final value = r.value;
    if (value is! String) return null;
    if (value == 'none') {
      final previous = _sourceKey;
      if (previous == null) return null;
      _sourceKey = null;
      final label = _labels[previous] ?? previous;
      return _cached(
        'src|stop|$previous',
        () => ClassifiedMetric.v2(
          category: EventCategory.input,
          phase: EventPhase.stopped,
          inputKey: previous,
          inputLabel: label,
        ),
      );
    }
    final label = r.valueLabel ?? _subjects[r.run]?[value]?.label ?? value;
    final key = label.trim().toLowerCase().replaceAll(RegExp(r'\s+'), ' ');
    _sourceKey = key;
    _labels[key] = label;
    final automatic = r.cause == null ? null : !(r.cause == 'user' || r.cause == 'remote');
    return _cached(
      'src|$key|$label|$automatic',
      () => ClassifiedMetric.v2(
        category: EventCategory.input,
        phase: EventPhase.started,
        inputKey: key,
        inputLabel: label,
        automatic: automatic,
      ),
    );
  }

  final Map<String, String> _labels = {};

  ClassifiedMetric? _control(V2Record r, String event) {
    final word = switch (event) {
      'pressed' => 'Pressed',
      'held' => 'Held',
      'released' => 'Released',
      'x-tapped' => 'Tapped',
      'x-repeated' => 'Repeated',
      _ => null,
    };
    if (word == null) return null;
    final label = _label(r);
    final role = _subject(r)?.extra['role'];
    return _cached('ctl|$label|$word|$role', () {
      // The Event recognition settings read the label as a v1 control
      // trace; a declared role then decides help, navigation and repeat.
      final read = classifier.classify('$label $word', 'Trace');
      final help = role == null ? read.category == EventCategory.help : role == 'help';
      return ClassifiedMetric.v2(
        category: help ? EventCategory.help : EventCategory.uiTrace,
        controlName: read.controlName ?? label,
        uiEvent: read.uiEvent,
        isNavigation: role == null ? read.isNavigation : role == 'navigation',
        isRepeatable: role == null ? read.isRepeatable : role == 'repeat',
        isSlider: read.isSlider,
      );
    });
  }

  ClassifiedMetric _cached(String key, ClassifiedMetric Function() build) =>
      _cache.putIfAbsent(key, build);
}
