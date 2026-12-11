import 'package:avsm_client/avsm_client.dart';
import 'package:material_ui/material_ui.dart';
import 'package:shared_preferences/shared_preferences.dart';

/// The person's preferences, kept on this device.
class SettingsState extends ChangeNotifier {
  SettingsState._(this._prefs) {
    _themeMode = ThemeMode.values.asNameMap()[_prefs.getString(_kTheme)] ?? ThemeMode.system;
    _highContrast = _prefs.getBool(_kHighContrast) ?? false;
    _reduceMotion = _prefs.getBool(_kReduceMotion) ?? false;
    _textScale = (_prefs.getDouble(_kTextScale) ?? 1.0).clamp(minTextScale, maxTextScale);
    _use24Hour = _prefs.getBool(_k24Hour) ?? false;
    _announceChanges = _prefs.getBool(_kAnnounce) ?? true;
    _serverAddress = _prefs.getString(_kAddress);
    _lastUsername = _prefs.getString(_kUsername);
    final pem = _prefs.getString(_kTrustedCa);
    if (pem != null) {
      try {
        _trustedCa = CaCertificate.parse(pem);
      } on FormatException {
        _trustedCa = null;
      }
    }
  }

  static Future<SettingsState> load() async =>
      SettingsState._(await SharedPreferences.getInstance());

  final SharedPreferences _prefs;

  static const _kTheme = 'theme_mode';
  static const _kHighContrast = 'high_contrast';
  static const _kReduceMotion = 'reduce_motion';
  static const _kTextScale = 'text_scale';
  static const _k24Hour = 'use_24_hour';
  static const _kAnnounce = 'announce_changes';
  static const _kAddress = 'server_address';
  static const _kUsername = 'last_username';
  static const _kTrustedCa = 'trusted_ca_pem';

  static const double minTextScale = 1.0;
  static const double maxTextScale = 2.0;

  late ThemeMode _themeMode;
  late bool _highContrast;
  late bool _reduceMotion;
  late double _textScale;
  late bool _use24Hour;
  late bool _announceChanges;
  String? _serverAddress;
  String? _lastUsername;
  CaCertificate? _trustedCa;

  ThemeMode get themeMode => _themeMode;
  bool get highContrast => _highContrast;
  bool get reduceMotion => _reduceMotion;

  /// Multiplies the system text size.
  double get textScale => _textScale;
  bool get use24Hour => _use24Hour;

  /// Whether screen readers hear a short summary of changes, at most every
  /// 10 seconds.
  bool get announceChanges => _announceChanges;

  /// Desktop only: the server the app signs in to.
  String? get serverAddress => _serverAddress;
  String? get lastUsername => _lastUsername;

  /// Desktop only: a server certificate authority the person chose to trust.
  CaCertificate? get trustedCa => _trustedCa;

  set themeMode(ThemeMode v) => _set(() => _themeMode = v, () => _prefs.setString(_kTheme, v.name));
  set highContrast(bool v) =>
      _set(() => _highContrast = v, () => _prefs.setBool(_kHighContrast, v));
  set reduceMotion(bool v) =>
      _set(() => _reduceMotion = v, () => _prefs.setBool(_kReduceMotion, v));
  set textScale(double v) {
    final c = v.clamp(minTextScale, maxTextScale);
    _set(() => _textScale = c, () => _prefs.setDouble(_kTextScale, c));
  }

  set use24Hour(bool v) => _set(() => _use24Hour = v, () => _prefs.setBool(_k24Hour, v));
  set announceChanges(bool v) =>
      _set(() => _announceChanges = v, () => _prefs.setBool(_kAnnounce, v));
  set serverAddress(String? v) => _set(
    () => _serverAddress = v,
    () => v == null ? _prefs.remove(_kAddress) : _prefs.setString(_kAddress, v),
  );
  set lastUsername(String? v) => _set(
    () => _lastUsername = v,
    () => v == null ? _prefs.remove(_kUsername) : _prefs.setString(_kUsername, v),
  );
  set trustedCa(CaCertificate? v) => _set(
    () => _trustedCa = v,
    () => v == null ? _prefs.remove(_kTrustedCa) : _prefs.setString(_kTrustedCa, v.pem),
  );

  void _set(void Function() apply, Future<bool> Function() save) {
    apply();
    save();
    notifyListeners();
  }
}
