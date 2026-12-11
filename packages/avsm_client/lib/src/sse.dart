// A Server-Sent Events decoder following the HTML standard's
// "interpreting an event stream" rules.

import 'dart:async';
import 'dart:convert';

/// One item read from an event stream.
sealed class SseFrame {
  const SseFrame();
}

/// A dispatched event.
class SseEvent extends SseFrame {
  const SseEvent({required this.id, required this.type, required this.data});

  /// The last event ID seen so far (it carries over to later events).
  final String id;

  /// `message` when the event had no `event:` field.
  final String type;
  final String data;

  @override
  String toString() => 'SseEvent($id, $type, $data)';
}

/// A comment line (`: keep-alive`). It carries no data but shows the
/// connection is alive.
class SseComment extends SseFrame {
  const SseComment(this.text);
  final String text;
}

/// A `retry:` field: the reconnect delay the server suggests.
class SseRetry extends SseFrame {
  const SseRetry(this.delay);
  final Duration delay;
}

/// Decodes UTF-8 bytes of a `text/event-stream` body into [SseFrame]s.
/// An event the stream ends in the middle of is dropped.
class SseDecoder extends StreamTransformerBase<List<int>, SseFrame> {
  const SseDecoder();

  @override
  Stream<SseFrame> bind(Stream<List<int>> stream) {
    var lastId = '';
    var type = '';
    final data = StringBuffer();
    var hasData = false;
    var first = true;

    return stream
        .transform(const Utf8Decoder(allowMalformed: true))
        .transform(const LineSplitter())
        .expand((line) {
          if (first) {
            first = false;
            if (line.startsWith('﻿')) line = line.substring(1);
          }
          if (line.isEmpty) {
            final out = hasData
                ? <SseFrame>[
                    SseEvent(
                      id: lastId,
                      type: type.isEmpty ? 'message' : type,
                      data: data.toString(),
                    ),
                  ]
                : const <SseFrame>[];
            type = '';
            data.clear();
            hasData = false;
            return out;
          }
          if (line.startsWith(':')) {
            return [SseComment(line.substring(1).trimLeft())];
          }
          final colon = line.indexOf(':');
          final field = colon < 0 ? line : line.substring(0, colon);
          var value = colon < 0 ? '' : line.substring(colon + 1);
          if (value.startsWith(' ')) value = value.substring(1);
          switch (field) {
            case 'event':
              type = value;
            case 'data':
              if (hasData) data.write('\n');
              data.write(value);
              hasData = true;
            case 'id':
              if (!value.contains('\u0000')) lastId = value;
            case 'retry':
              if (value.isNotEmpty && RegExp(r'^\d+$').hasMatch(value)) {
                return [SseRetry(Duration(milliseconds: int.parse(value)))];
              }
          }
          return const <SseFrame>[];
        });
  }
}
