import 'package:avsm_client/avsm_client.dart';
import 'package:flutter/semantics.dart';
import 'package:material_ui/material_ui.dart';
import 'package:provider/provider.dart';

import '../state/live_state.dart';
import '../state/session_state.dart';
import '../state/settings_state.dart';
import 'navigation.dart';
import 'screens/attention_screen.dart';
import 'screens/home_screen.dart';
import 'screens/live_feed_screen.dart';
import 'screens/rooms_screen.dart';
import 'screens/settings_screen.dart';
import 'widgets/common.dart';
import 'widgets/freshness_bar.dart';

/// Keeps each visited list mounted for the duration of the session.
class AppShell extends StatefulWidget {
  const AppShell({super.key});

  @override
  State<AppShell> createState() => _AppShellState();
}

class _AppShellState extends State<AppShell> {
  late final LiveState _live = context.read<LiveState>();
  late final DashboardHistory _history = context.read<DashboardHistory>();
  final _visited = <AppTab>{};
  final _headings = {
    for (final tab in AppTab.values)
      tab: FocusNode(debugLabel: '${tab.label} list heading', skipTraversal: true),
  };
  Animation<double>? _roomTransition;
  RoomVisit? _room;
  FocusNode? _opener;
  String? _openedKey;

  @override
  void initState() {
    super.initState();
    _live.addListener(_watchLink);
    _history.addListener(_restoreFocus);
  }

  @override
  void dispose() {
    _roomTransition?.removeStatusListener(_afterRoomTransition);
    _history.removeListener(_restoreFocus);
    _live.removeListener(_watchLink);
    _live.announcer = null;
    for (final node in _headings.values) {
      node.dispose();
    }
    super.dispose();
  }

  void _watchLink() {
    if (_live.link == LinkState.signedOut) {
      context.read<SessionState>().sessionEnded();
    }
  }

  void _openRoom(String name, FocusNode opener) {
    _history.openRoom(context, name);
    _opener = opener;
    _openedKey = _history.roomKey;
  }

  void _restoreFocus() {
    final previous = _room;
    _room = _history.room;
    if (_room != null && _openedKey != _history.roomKey) _opener = null;
    if (previous == null || _room != null) return;
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (!mounted || _history.room != null) return;
      final transition = _roomTransition;
      if (transition != null && transition.status != AnimationStatus.dismissed) {
        transition.addStatusListener(_afterRoomTransition);
      } else {
        _focusList();
      }
    });
  }

  void _afterRoomTransition(AnimationStatus status) {
    if (status != AnimationStatus.dismissed) return;
    _roomTransition?.removeStatusListener(_afterRoomTransition);
    WidgetsBinding.instance.addPostFrameCallback((_) => _focusList());
  }

  void _focusList() {
    if (!mounted || _history.room != null) return;
    final opener = _opener;
    final focus = opener?.context?.mounted == true && opener!.canRequestFocus
        ? opener
        : _headings[_history.tab];
    focus?.requestFocus();
  }

  void _announce(String message) {
    if (!mounted) return;
    SemanticsService.sendAnnouncement(
      View.of(context),
      message,
      TextDirection.ltr,
      assertiveness: Assertiveness.polite,
    );
  }

  @override
  Widget build(BuildContext context) {
    _roomTransition = ModalRoute.of(context)?.secondaryAnimation;
    final nav = context.watch<DashboardHistory>();
    _visited.add(nav.tab);
    _live
      ..announcer = _announce
      ..announceChanges = context.select<SettingsState, bool>((s) => s.announceChanges);

    Widget page(AppTab tab) => switch (tab) {
      AppTab.home => HomeScreen(onNavigate: (tab) => nav.tab = tab),
      AppTab.attention => AttentionScreen(onOpenRoom: _openRoom, headingFocus: _headings[tab]!),
      AppTab.rooms => RoomsScreen(onOpenRoom: _openRoom, headingFocus: _headings[tab]!),
      AppTab.feed => LiveFeedScreen(onOpenRoom: _openRoom, headingFocus: _headings[tab]!),
      AppTab.settings => const SettingsScreen(),
    };

    const icons = [
      (Icons.home_outlined, Icons.home),
      (Icons.flag_outlined, Icons.flag),
      (Icons.meeting_room_outlined, Icons.meeting_room),
      (Icons.bolt_outlined, Icons.bolt),
      (Icons.settings_outlined, Icons.settings),
    ];
    final attentionCount = context.select<LiveState, int>((l) => l.attention.length);
    Widget icon(AppTab tab, IconData data) => tab == AppTab.attention && attentionCount > 0
        ? Badge(label: Text('$attentionCount'), child: Icon(data))
        : Icon(data);

    final body = Column(
      children: [
        const FreshnessBar(),
        Expanded(
          child: Center(
            child: ConstrainedBox(
              constraints: const BoxConstraints(maxWidth: 1040),
              child: IndexedStack(
                index: nav.tab.index,
                sizing: StackFit.expand,
                children: [
                  for (final tab in AppTab.values)
                    _visited.contains(tab)
                        ? ExcludeFocus(excluding: tab != nav.tab, child: page(tab))
                        : const SizedBox.shrink(),
                ],
              ),
            ),
          ),
        ),
      ],
    );

    return LayoutBuilder(
      builder: (context, constraints) {
        final rail = constraints.maxWidth >= 600;
        return PageTitle(
          page: nav.tab.label,
          child: Scaffold(
            body: SafeArea(
              child: Row(
                children: [
                  if (rail) ...[
                    NavigationRail(
                      selectedIndex: nav.tab.index,
                      onDestinationSelected: (i) => nav.tab = AppTab.values[i],
                      labelType: NavigationRailLabelType.all,
                      destinations: [
                        for (final tab in AppTab.values)
                          NavigationRailDestination(
                            icon: icon(tab, icons[tab.index].$1),
                            selectedIcon: icon(tab, icons[tab.index].$2),
                            label: Text(tab.label),
                          ),
                      ],
                    ),
                    const VerticalDivider(width: 1),
                  ],
                  Expanded(key: const ValueKey('monitoring-body'), child: body),
                ],
              ),
            ),
            bottomNavigationBar: rail
                ? null
                : NavigationBar(
                    selectedIndex: nav.tab.index,
                    onDestinationSelected: (i) => nav.tab = AppTab.values[i],
                    destinations: [
                      for (final tab in AppTab.values)
                        NavigationDestination(
                          icon: icon(tab, icons[tab.index].$1),
                          selectedIcon: icon(tab, icons[tab.index].$2),
                          label: tab.label,
                        ),
                    ],
                  ),
          ),
        );
      },
    );
  }
}
