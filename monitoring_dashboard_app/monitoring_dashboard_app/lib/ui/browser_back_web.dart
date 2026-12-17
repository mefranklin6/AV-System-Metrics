import 'dart:js_interop';

@JS('history.back')
external void _historyBack();

bool goBackInBrowser() {
  _historyBack();
  return true;
}
