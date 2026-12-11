import 'package:avsm_client/avsm_client.dart';
import 'package:material_ui/material_ui.dart';
import 'package:provider/provider.dart';

import 'state/live_state.dart';
import 'state/session_state.dart';
import 'state/settings_state.dart';
import 'ui/clock.dart';
import 'ui/navigation.dart';
import 'ui/shell.dart';
import 'ui/sign_in_screen.dart';
import 'ui/theme/app_theme.dart';
import 'ui/theme/motion.dart';
import 'ui/widgets/focus_ring.dart';

/// Builds the live status engine for a signed-in client. Replaced in tests.
typedef LiveFactory = LiveState Function(AvsmClient client);

LiveState _defaultLive(AvsmClient client) => LiveState(LiveStatusSync(client))..start();

class DashboardApp extends StatefulWidget {
  const DashboardApp({
    super.key,
    required this.settings,
    required this.session,
    this.clock,
    this.liveFactory = _defaultLive,
    this.signIn = const SignInScreen(),
  });

  final SettingsState settings;
  final SessionState session;
  final NowClock? clock;
  final LiveFactory liveFactory;
  final Widget signIn;

  @override
  State<DashboardApp> createState() => _DashboardAppState();
}

class _DashboardAppState extends State<DashboardApp> with WidgetsBindingObserver {
  late final NowClock _clock = widget.clock ?? NowClock();
  bool _platformReducesMotion = false;

  @override
  void initState() {
    super.initState();
    WidgetsBinding.instance.addObserver(this);
    _platformReducesMotion = _readPlatformReduceMotion();
  }

  static bool _readPlatformReduceMotion() =>
      WidgetsBinding.instance.platformDispatcher.accessibilityFeatures.disableAnimations;

  @override
  void didChangeAccessibilityFeatures() {
    final reduce = _readPlatformReduceMotion();
    if (reduce != _platformReducesMotion) setState(() => _platformReducesMotion = reduce);
  }

  @override
  void dispose() {
    WidgetsBinding.instance.removeObserver(this);
    if (widget.clock == null) _clock.dispose();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) {
    return MultiProvider(
      providers: [
        ChangeNotifierProvider<SettingsState>.value(value: widget.settings),
        ChangeNotifierProvider<SessionState>.value(value: widget.session),
        ChangeNotifierProvider<NowClock>.value(value: _clock),
      ],
      child: Consumer<SettingsState>(
        builder: (context, s, _) {
          final reduceMotion = s.reduceMotion || _platformReducesMotion;
          return MaterialApp(
            title: 'AV Monitoring Dashboard',
            debugShowCheckedModeBanner: false,
            themeMode: s.themeMode,
            theme: AppTheme.light(highContrast: s.highContrast, reduceMotion: reduceMotion),
            darkTheme: AppTheme.dark(highContrast: s.highContrast, reduceMotion: reduceMotion),
            highContrastTheme: AppTheme.light(highContrast: true, reduceMotion: reduceMotion),
            highContrastDarkTheme: AppTheme.dark(highContrast: true, reduceMotion: reduceMotion),
            themeAnimationDuration: reduceMotion
                ? Duration.zero
                : const Duration(milliseconds: 250),
            builder: (context, child) {
              final mq = MediaQuery.of(context);
              final systemScale = mq.textScaler.scale(14) / 14;
              final scaler = TextScaler.linear(systemScale * s.textScale)
                  .clamp(minScaleFactor: 1.0, maxScaleFactor: 3.0);
              return MediaQuery(
                data: mq.copyWith(
                  textScaler: scaler,
                  disableAnimations: reduceMotion || mq.disableAnimations,
                ),
                child: MotionPreferences(
                  reduceMotion: reduceMotion,
                  child: FocusRingOverlay(child: child ?? const SizedBox.shrink()),
                ),
              );
            },
            home: _Gate(liveFactory: widget.liveFactory, signIn: widget.signIn),
          );
        },
      ),
    );
  }
}

/// Sign-in until there is a session; then the dashboard, with live state
/// and navigation that last for that session only.
class _Gate extends StatelessWidget {
  const _Gate({required this.liveFactory, required this.signIn});

  final LiveFactory liveFactory;
  final Widget signIn;

  @override
  Widget build(BuildContext context) {
    final session = context.watch<SessionState>();
    switch (session.stage) {
      case SessionStage.checking:
        return const Scaffold(
          body: Center(child: CircularProgressIndicator(semanticsLabel: 'Checking your session')),
        );
      case SessionStage.signedOut:
        return signIn;
      case SessionStage.signedIn:
        return MultiProvider(
          key: ValueKey(session.generation),
          providers: [
            ChangeNotifierProvider<LiveState>(create: (_) => liveFactory(session.client!)),
            ChangeNotifierProvider<NavigationState>(create: (_) => NavigationState()),
          ],
          child: const _SessionNavigator(),
        );
    }
  }
}

/// The signed-in pages get their own navigator, so pages opened from the
/// shell (a room on a phone) see this session's state and close with it.
class _SessionNavigator extends StatefulWidget {
  const _SessionNavigator();

  @override
  State<_SessionNavigator> createState() => _SessionNavigatorState();
}

class _SessionNavigatorState extends State<_SessionNavigator> {
  final _navigator = GlobalKey<NavigatorState>();

  @override
  Widget build(BuildContext context) => NavigatorPopHandler<Object?>(
    onPopWithResult: (_) => _navigator.currentState?.maybePop(),
    child: Navigator(
      key: _navigator,
      onGenerateRoute: (_) => MaterialPageRoute<void>(builder: (_) => const AppShell()),
    ),
  );
}
