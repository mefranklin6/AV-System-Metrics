import 'package:flutter/foundation.dart' show kIsWeb;
import 'package:flutter/semantics.dart';
import 'package:material_ui/material_ui.dart';

import 'app.dart';
import 'state/session_state.dart';
import 'state/settings_state.dart';

Future<void> main() async {
  WidgetsFlutterBinding.ensureInitialized();
  if (kIsWeb) {
    // Keep the accessibility tree on so screen readers work without first
    // finding Flutter's hidden "Enable accessibility" button.
    SemanticsBinding.instance.ensureSemantics();
  }
  final settings = await SettingsState.load();
  final session = SessionState(settings: settings)..restore();
  runApp(DashboardApp(settings: settings, session: session));
}
