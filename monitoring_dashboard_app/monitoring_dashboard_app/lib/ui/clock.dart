import 'dart:async';

import 'package:flutter/foundation.dart';

/// The current time for relative times ("12 minutes ago"), ticking so they
/// stay current. Tests use [NowClock.fixed].
class NowClock extends ChangeNotifier {
  NowClock({Duration every = const Duration(seconds: 15)}) : _fixed = null {
    _timer = Timer.periodic(every, (_) => notifyListeners());
  }

  NowClock.fixed(DateTime this._fixed);

  final DateTime? _fixed;
  Timer? _timer;

  DateTime get now => _fixed ?? DateTime.now();

  @override
  void dispose() {
    _timer?.cancel();
    super.dispose();
  }
}
