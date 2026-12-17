import 'package:material_ui/material_ui.dart';

import '../navigation.dart';
import 'common.dart';

class MonitoringList extends StatelessWidget {
  const MonitoringList({
    super.key,
    required this.title,
    required this.headingFocus,
    required this.controls,
    required this.count,
    required this.rowBuilder,
    required this.rowIndices,
    required this.empty,
  });

  final String title;
  final FocusNode headingFocus;
  final Widget controls;
  final int count;
  final IndexedWidgetBuilder rowBuilder;
  final Map<Key, int> rowIndices;
  final Widget empty;

  @override
  Widget build(BuildContext context) => CustomScrollView(
    primary: false,
    slivers: [
      SliverPadding(
        padding: const EdgeInsets.fromLTRB(16, 12, 16, 12),
        sliver: SliverToBoxAdapter(
          child: Column(
            crossAxisAlignment: CrossAxisAlignment.stretch,
            children: [
              Focus(focusNode: headingFocus, child: Heading(title)),
              const SizedBox(height: 12),
              controls,
            ],
          ),
        ),
      ),
      SliverPadding(
        padding: const EdgeInsets.fromLTRB(16, 0, 16, 16),
        sliver: count == 0
            ? SliverToBoxAdapter(child: empty)
            : SliverList.builder(
                itemCount: count,
                itemBuilder: rowBuilder,
                findChildIndexCallback: (key) => rowIndices[key],
              ),
      ),
    ],
  );
}

class MonitoringFilters extends StatelessWidget {
  const MonitoringFilters({super.key, required this.children});

  final List<Widget> children;

  @override
  Widget build(BuildContext context) => LayoutBuilder(
    builder: (context, constraints) {
      final width = constraints.maxWidth;
      final largeText = MediaQuery.textScalerOf(context).scale(14) > 21;
      final columns = width >= 760 && !largeText
          ? 3
          : width >= 520 && !largeText
          ? 2
          : 1;
      const gap = 12.0;
      return Wrap(
        spacing: gap,
        runSpacing: gap,
        children: [
          for (final child in children)
            SizedBox(width: (width - (columns - 1) * gap) / columns, child: child),
        ],
      );
    },
  );
}

class MonitoringFilter<T> extends StatelessWidget {
  const MonitoringFilter({
    super.key,
    required this.label,
    required this.value,
    required this.options,
    required this.onChanged,
  });

  final String label;
  final T value;
  final Map<T, String> options;
  final ValueChanged<T> onChanged;

  @override
  Widget build(BuildContext context) => DropdownButtonHideUnderline(
    child: InputDecorator(
      decoration: InputDecoration(
        labelText: label,
        labelStyle: TextStyle(color: Theme.of(context).colorScheme.onSurface),
        contentPadding: const EdgeInsets.symmetric(horizontal: 12, vertical: 4),
      ),
      child: DropdownButton<T>(
        value: value,
        style: Theme.of(context).textTheme.bodyLarge
            ?.copyWith(color: Theme.of(context).colorScheme.onSurface),
        isExpanded: true,
        itemHeight: null,
        items: [
          for (final option in options.entries)
            DropdownMenuItem(
              value: option.key,
              child: ConstrainedBox(
                constraints: const BoxConstraints(minHeight: 48),
                child: Align(
                  alignment: AlignmentDirectional.centerStart,
                  child: Text(option.value),
                ),
              ),
            ),
        ],
        onChanged: (value) {
          if (value != null) onChanged(value);
        },
      ),
    ),
  );
}

/// Owns the focus node for a room opener for as long as its row is mounted.
class RoomLink extends StatefulWidget {
  const RoomLink({super.key, required this.name, required this.onOpen, required this.builder});

  final String name;
  final OpenRoom onOpen;
  final Widget Function(FocusNode focus, VoidCallback open) builder;

  @override
  State<RoomLink> createState() => _RoomLinkState();
}

class _RoomLinkState extends State<RoomLink> {
  final _focus = FocusNode();

  @override
  void dispose() {
    _focus.dispose();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) =>
      widget.builder(_focus, () => widget.onOpen(widget.name, _focus));
}
