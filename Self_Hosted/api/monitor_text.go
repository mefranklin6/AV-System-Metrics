package main

import (
	"fmt"
	"strings"
	"time"
)

// Attention summaries state what the data shows: counts, states, and the
// configured periods. They never suggest a cause or an action, never judge
// ("failing", "critical"), and never assume a help desk or ticket system.
// They leave out clock times and elapsed times, which would go stale; the
// facts carry the times, and apps show them in the reader's time zone.
// TestAttentionWording checks every template against a list of words that
// would break these rules.

func attentionSummary(item attentionItem) string {
	f := item.Facts
	device := ""
	if item.Device != nil {
		device = *item.Device
	}
	switch item.Kind {
	case attentionRoomOffline:
		text := fmt.Sprintf("%s has not reported for more than %s.", item.ClientName, formatPeriod(f.OfflineAfter))
		switch f.IntervalSource {
		case intervalDeclared:
			text += fmt.Sprintf(" It reports every %s.", formatPeriod(f.HeartbeatInterval))
		case intervalObserved:
			text += fmt.Sprintf(" It has been reporting about every %s.", formatPeriod(f.HeartbeatInterval))
		}
		return text
	case attentionDeviceDisconnected:
		text := fmt.Sprintf("%s in %s is %s.", device, item.ClientName, f.State)
		if f.Source == sourceSnapshot {
			text += " This comes from the room's latest status report."
		}
		return text
	case attentionDeviceRepeatedChanges:
		return fmt.Sprintf("%s in %s changed between Connected and Disconnected %s in the last %s. The latest report is %s.",
			device, item.ClientName, formatTimes(f.Changes), formatPeriod(f.Window), f.LastChangeState)
	case attentionRoomRepeatedlyOffline:
		return fmt.Sprintf("%s stopped reporting and then reported again %s in the last %s.",
			item.ClientName, formatTimes(f.ReturnedOnlineTimes), formatPeriod(f.Window))
	}
	return ""
}

func formatTimes(n int) string {
	if n == 1 {
		return "once"
	}
	return fmt.Sprintf("%d times", n)
}

// formatPeriod writes a duration in words, largest units first:
// "15 minutes", "1 hour 30 minutes", "2 days".
func formatPeriod(d time.Duration) string {
	if d < time.Minute {
		return plural(int(d/time.Second), "second")
	}
	units := []struct {
		size time.Duration
		name string
	}{{day, "day"}, {time.Hour, "hour"}, {time.Minute, "minute"}}
	var parts []string
	for _, u := range units {
		if n := int(d / u.size); n > 0 {
			parts = append(parts, plural(n, u.name))
			d -= time.Duration(n) * u.size
		}
	}
	return strings.Join(parts, " ")
}

func plural(n int, unit string) string {
	if n == 1 {
		return "1 " + unit
	}
	return fmt.Sprintf("%d %ss", n, unit)
}
