import 'package:flutter/foundation.dart';

enum AppTab { attention, rooms, feed, settings }

/// The selected tab and room. On wide screens the room shows beside the
/// list; on narrow ones it opens as its own page.
class NavigationState extends ChangeNotifier {
  AppTab get tab => _tab;
  AppTab _tab = AppTab.attention;

  String? get selectedRoom => _selectedRoom;
  String? _selectedRoom;

  set tab(AppTab t) {
    if (t == _tab) return;
    _tab = t;
    notifyListeners();
  }

  void selectRoom(String? name) {
    if (name == _selectedRoom) return;
    _selectedRoom = name;
    notifyListeners();
  }
}
