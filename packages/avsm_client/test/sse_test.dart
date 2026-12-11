import 'dart:async';
import 'dart:convert';

import 'package:avsm_client/avsm_client.dart';
import 'package:test/test.dart';

Future<List<SseFrame>> decode(List<String> chunks) =>
    Stream<List<int>>.fromIterable(chunks.map(utf8.encode)).transform(const SseDecoder()).toList();

void main() {
  test('decodes events, comments, and retry across chunk boundaries', () async {
    final frames = await decode([
      '﻿retry: 5000\n\nid: a-1\nev',
      'ent: device\ndata: {"x":',
      '1}\n\n: keep-alive\n\r\nid: a-2\r\nevent: event\r\ndata: one\r\ndata: two\r\n\r\n',
      'data: no id or type\r\r',
    ]);
    expect(frames[0], isA<SseRetry>().having((r) => r.delay, 'delay', const Duration(seconds: 5)));
    expect(
      frames[1],
      isA<SseEvent>()
          .having((e) => e.id, 'id', 'a-1')
          .having((e) => e.type, 'type', 'device')
          .having((e) => e.data, 'data', '{"x":1}'),
    );
    expect(frames[2], isA<SseComment>().having((c) => c.text, 'text', 'keep-alive'));
    expect(frames[3], isA<SseEvent>().having((e) => e.data, 'data', 'one\ntwo'));
    // The last ID carries over; the type defaults to message.
    expect(
      frames[4],
      isA<SseEvent>().having((e) => e.id, 'id', 'a-2').having((e) => e.type, 'type', 'message'),
    );
    expect(frames, hasLength(5));
  });

  test('drops an event the stream ends in the middle of, and events without data', () async {
    final frames = await decode(['event: client\n\nid: x-1\nevent: client\ndata: {}']);
    expect(frames, isEmpty);
  });

  test('ignores unknown fields, a non-numeric retry, and an id with NUL', () async {
    final frames = await decode(['foo: bar\nretry: 5s\nid: a\u0000b\ndata: d\n\n']);
    expect(frames.single, isA<SseEvent>().having((e) => e.id, 'id', ''));
  });
}
