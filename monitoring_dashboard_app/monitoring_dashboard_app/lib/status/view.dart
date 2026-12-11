// Derived views of live status for the screens. Plain Dart.

import 'package:avsm_client/avsm_client.dart';

import 'format.dart';

class RoomRow {
  RoomRow(this.status, this.items) : building = buildingOf(status.clientName);

  final ClientStatus status;
  final List<AttentionItem> items;
  final String building;

  String get name => status.clientName;
  bool get needsAttention => items.isNotEmpty;
}

enum RoomFilter { all, attention, offline }

enum RoomSort { attentionFirst, name }

/// Rooms matching [query] (case-insensitive, name or building) and
/// [filter], sorted.
List<RoomRow> roomRows(
  Map<String, ClientStatus> clients,
  Iterable<AttentionItem> attention, {
  String query = '',
  RoomFilter filter = RoomFilter.all,
  RoomSort sort = RoomSort.attentionFirst,
}) {
  final byRoom = <String, List<AttentionItem>>{};
  for (final item in attention) {
    (byRoom[item.clientName] ??= []).add(item);
  }
  final q = query.trim().toLowerCase();
  final rows =
      [
        for (final c in clients.values)
          RoomRow(c, (byRoom[c.clientName] ?? [])..sort(AttentionItem.compare)),
      ].where((r) {
        if (q.isNotEmpty &&
            !r.name.toLowerCase().contains(q) &&
            !r.building.toLowerCase().contains(q)) {
          return false;
        }
        return switch (filter) {
          RoomFilter.all => true,
          RoomFilter.attention => r.needsAttention,
          RoomFilter.offline => r.status.presence.state == 'offline',
        };
      }).toList();
  rows.sort((a, b) {
    if (sort == RoomSort.attentionFirst && a.needsAttention != b.needsAttention) {
      return a.needsAttention ? -1 : 1;
    }
    return a.name.compareTo(b.name);
  });
  return rows;
}

/// Groups [rows] by building, keeping their order inside each group.
/// Buildings are in order of their first room.
Map<String, List<RoomRow>> byBuilding(List<RoomRow> rows) {
  final groups = <String, List<RoomRow>>{};
  for (final r in rows) {
    (groups[r.building] ??= []).add(r);
  }
  return groups;
}

/// Attention items matching [kind] (null for all), [building] (null for
/// all), and [query], in the server's order.
List<AttentionItem> attentionRows(
  Iterable<AttentionItem> items, {
  String? kind,
  String? building,
  String query = '',
}) {
  final q = query.trim().toLowerCase();
  return items.where((i) {
    if (kind != null && i.kind != kind) return false;
    if (building != null && buildingOf(i.clientName) != building) return false;
    if (q.isNotEmpty &&
        !i.clientName.toLowerCase().contains(q) &&
        !(i.device ?? '').toLowerCase().contains(q)) {
      return false;
    }
    return true;
  }).toList()..sort(AttentionItem.compare);
}

/// What changed between two views, for screen reader announcements.
class ChangeSummary {
  int wentOffline = 0;
  int backOnline = 0;
  int opened = 0;
  int closed = 0;

  bool get isEmpty => wentOffline + backOnline + opened + closed == 0;

  void add(
    Map<String, ClientStatus> before,
    Map<String, ClientStatus> after,
    Set<String> itemsBefore,
    Set<String> itemsAfter,
  ) {
    after.forEach((name, c) {
      final was = before[name]?.presence.state;
      final now = c.presence.state;
      if (was == null || was == now) return;
      if (now == 'offline') wentOffline++;
      if (was == 'offline' && now == 'online') backOnline++;
    });
    opened += itemsAfter.difference(itemsBefore).length;
    closed += itemsBefore.difference(itemsAfter).length;
  }

  /// "2 rooms went offline. 1 attention item opened."
  String describe() {
    final parts = <String>[
      if (wentOffline > 0) '${plural(wentOffline, 'room')} went offline.',
      if (backOnline > 0) '${plural(backOnline, 'room')} back online.',
      if (opened > 0) '${plural(opened, 'attention item')} opened.',
      if (closed > 0) '${plural(closed, 'attention item')} closed.',
    ];
    return parts.join(' ');
  }
}
