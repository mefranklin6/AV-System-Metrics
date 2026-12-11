# avsm_client

Dart client for the AV System Metrics API server
([Self_Hosted/api](../../Self_Hosted/api/README.md)). The Monitoring
Dashboard and the Metrics Visualizer use it, and it has no Flutter
dependency, so any Dart program can too.

It provides:

- `AvsmClient`: sign-in, API tokens, `/api/v1/info`, the live status
  endpoints, and the live stream. `getJson` reads any other `GET` endpoint,
  such as the history endpoints, and can be cancelled. Errors are
  `ApiException`s read from the server's problem documents, and short rate
  limits are waited out.
- `LiveStatusSync`: loads the status snapshots and follows the live stream
  from their position. It reconnects with the last message ID, loads the
  snapshots again on a `reset`, and keeps open room details current.
- `SseDecoder`: a Server-Sent Events decoder.
- `ServerAddress` and `CaCertificate`: address and token checks, and trust
  for a server's generated certificate authority on desktop.

```dart
final client = AvsmClient(baseUrl: ServerAddress.parse('https://avsm.example.edu:8443'), token: token);
final live = LiveStatusSync(client);
live.changes.listen((_) => print('${live.attention.length} attention items'));
await live.start();
```

In a web app served by the API server, sign in with `client.login` and the
browser keeps the session cookie. Elsewhere the client keeps it in
`sessionCookie`.

## Tests

```sh
dart pub get
dart analyze
dart test
```
