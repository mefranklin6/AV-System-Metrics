import 'package:material_ui/material_ui.dart';

import 'browser_back.dart' if (dart.library.js_interop) 'browser_back_web.dart';

enum AppTab {
  home('Home'),
  attention('Attention'),
  rooms('Rooms'),
  feed('Live feed'),
  settings('Settings');

  const AppTab(this.label);
  final String label;
}

typedef OpenRoom = void Function(String name, FocusNode opener);

class RoomVisit {
  const RoomVisit(this.name, this.origin);
  final String name;
  final AppTab origin;
}

/// Room history contains opaque keys. The names and list state live only in
/// the signed-in session.
class DashboardHistory extends RouterDelegate<RouteInformation> with ChangeNotifier {
  final signedInNavigator = GlobalKey<NavigatorState>();
  final signedOutNavigator = GlobalKey<NavigatorState>();
  RoomVisit? _lastVisit;
  String? _lastKey;
  bool _returning = false;
  final _prefix = DateTime.now().microsecondsSinceEpoch;
  int _next = 0;
  String? _key;
  AppTab _tab = AppTab.home;

  AppTab get tab => _tab;
  RoomVisit? get room => _key == null ? null : _lastVisit;
  String? get roomKey => _key;

  set tab(AppTab tab) {
    if (_tab == tab) return;
    _tab = tab;
    notifyListeners();
  }

  void openRoom(BuildContext context, String name) {
    Router.navigate(context, () {
      _key = '$_prefix-${_next++}';
      _lastKey = _key;
      _lastVisit = RoomVisit(name, tab);
      notifyListeners();
    });
  }

  void reset() {
    _lastVisit = null;
    _lastKey = null;
    _returning = false;
    _key = null;
    _tab = AppTab.home;
    notifyListeners();
  }

  @override
  RouteInformation get currentConfiguration => RouteInformation(
    uri: Uri(path: '/'),
    state: _key,
  );

  @override
  Future<void> setNewRoutePath(RouteInformation configuration) async {
    _returning = false;
    _key = configuration.state == _lastKey ? _lastKey : null;
    if (room case final visit?) _tab = visit.origin;
    notifyListeners();
  }

  void backFromRoom() {
    if (room == null || _returning) return;
    _returning = goBackInBrowser();
    if (!_returning) closeRoom();
  }

  void closeRoom() {
    if (_key == null) return;
    _key = null;
    _returning = false;
    notifyListeners();
  }

  @override
  Future<bool> popRoute() async {
    return await (signedInNavigator.currentState ?? signedOutNavigator.currentState)?.maybePop() ??
        false;
  }

  late Widget Function(BuildContext) builder;

  @override
  Widget build(BuildContext context) => builder(context);
}

class DashboardRouteParser extends RouteInformationParser<RouteInformation> {
  const DashboardRouteParser();

  @override
  Future<RouteInformation> parseRouteInformation(RouteInformation routeInformation) async =>
      routeInformation;

  @override
  RouteInformation restoreRouteInformation(RouteInformation configuration) => configuration;
}
