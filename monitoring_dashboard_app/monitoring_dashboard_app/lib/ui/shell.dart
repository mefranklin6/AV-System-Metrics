import 'package:avsm_client/avsm_client.dart';
import 'package:flutter/semantics.dart';
import 'package:material_ui/material_ui.dart';
import 'package:provider/provider.dart';

import '../state/live_state.dart';
import '../state/session_state.dart';
import '../state/settings_state.dart';
import 'navigation.dart';
import 'screens/attention_screen.dart';
import 'screens/live_feed_screen.dart';
import 'screens/room_detail_screen.dart';
import 'screens/rooms_screen.dart';
import 'screens/settings_screen.dart';
import 'widgets/common.dart';
import 'widgets/freshness_bar.dart';

/// The signed-in app: navigation, the freshness bar, and the screens. On
/// wide windows a selected room shows beside the list.
class AppShell extends StatefulWidget {
  const AppShell({super.key});

  static const double railWidth = 600;
  static const double splitWidth = 1100;

  @override
  State<AppShell> createState() => _AppShellState();
}

class _AppShellState extends State<AppShell> {
  late final LiveState _live = context.read<LiveState>();

  @override
  void initState() {
    super.initState();
    _live.addListener(_watchLink);
  }

  @override
  void dispose() {
    _live.removeListener(_watchLink);
    _live.announcer = null;
    super.dispose();
  }

  void _watchLink() {
    if (_live.link == LinkState.signedOut) {
      context.read<SessionState>().sessionEnded();
    }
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
    final nav = context.watch<NavigationState>();
    _live
      ..announcer = _announce
      ..announceChanges = context.select<SettingsState, bool>((s) => s.announceChanges);

    return LayoutBuilder(
      builder: (context, constraints) {
        final wide = constraints.maxWidth >= AppShell.splitWidth;
        final rail = constraints.maxWidth >= AppShell.railWidth;

        void openRoom(String name) {
          if (wide) {
            nav.selectRoom(name);
          } else {
            Navigator.of(context).push(
              MaterialPageRoute<void>(
                builder: (_) => RoomDetailPage(name: name, freshness: const FreshnessBar()),
              ),
            );
          }
        }

        final page = switch (nav.tab) {
          AppTab.attention => AttentionScreen(onOpenRoom: openRoom),
          AppTab.rooms => RoomsScreen(
            onOpenRoom: openRoom,
            selected: wide ? nav.selectedRoom : null,
          ),
          AppTab.feed => LiveFeedScreen(onOpenRoom: openRoom),
          AppTab.settings => const SettingsScreen(),
        };
        final room = nav.selectedRoom;
        final content = wide && room != null && nav.tab != AppTab.settings
            ? Row(
                crossAxisAlignment: CrossAxisAlignment.stretch,
                children: [
                  Expanded(flex: 5, child: page),
                  const VerticalDivider(width: 1),
                  Expanded(
                    flex: 6,
                    child: RoomDetailPane(
                      key: ValueKey(room),
                      name: room,
                      onClose: () => nav.selectRoom(null),
                    ),
                  ),
                ],
              )
            : page;

        const destinations = [
          (Icons.flag_outlined, Icons.flag, 'Attention'),
          (Icons.meeting_room_outlined, Icons.meeting_room, 'Rooms'),
          (Icons.bolt_outlined, Icons.bolt, 'Live feed'),
          (Icons.settings_outlined, Icons.settings, 'Settings'),
        ];
        final attentionCount = context.select<LiveState, int>((l) => l.attention.length);
        Widget icon(int i, IconData data) => i == 0 && attentionCount > 0
            ? Badge(label: Text('$attentionCount'), child: Icon(data))
            : Icon(data);

        final body = Column(
          children: [
            const FreshnessBar(),
            Expanded(child: content),
          ],
        );

        return PageTitle(
          page: destinations[nav.tab.index].$3,
          child: Scaffold(
            appBar: AppBar(title: const Text('AV Monitoring')),
            body: rail
                ? Row(
                    children: [
                      NavigationRail(
                        selectedIndex: nav.tab.index,
                        onDestinationSelected: (i) => nav.tab = AppTab.values[i],
                        labelType: NavigationRailLabelType.all,
                        destinations: [
                          for (final (i, d) in destinations.indexed)
                            NavigationRailDestination(
                              icon: icon(i, d.$1),
                              selectedIcon: icon(i, d.$2),
                              label: Text(d.$3),
                            ),
                        ],
                      ),
                      const VerticalDivider(width: 1),
                      Expanded(child: body),
                    ],
                  )
                : body,
            bottomNavigationBar: rail
                ? null
                : NavigationBar(
                    selectedIndex: nav.tab.index,
                    onDestinationSelected: (i) => nav.tab = AppTab.values[i],
                    destinations: [
                      for (final (i, d) in destinations.indexed)
                        NavigationDestination(
                          icon: icon(i, d.$1),
                          selectedIcon: icon(i, d.$2),
                          label: d.$3,
                        ),
                    ],
                  ),
          ),
        );
      },
    );
  }
}
