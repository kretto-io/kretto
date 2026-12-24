package durationfmt

import (
	"strconv"
	"strings"
	"time"
)

// Format returns the compact duration form: 168h, 1h30m, 1m40s, 500ms, 0s
func Format(d time.Duration) string {
	if d >= time.Second {
		d = d.Round(time.Millisecond)
	}

	switch {
	case d == 0:
		return "0s"

	case d < 0:
		return "-" + Format(-d)

	case d%time.Second != 0:
		return d.String()
	}

	return formatWholeSeconds(int64(d / time.Second))
}

// Days returns the duration in days when it is a whole number of days and at least
// two: "7d" for 168h, "30d" for 720h
func Days(d time.Duration) string {
	if d < 48*time.Hour || d%(24*time.Hour) != 0 {
		return ""
	}

	return strconv.FormatInt(int64(d/(24*time.Hour)), 10) + "d"
}

// formatWholeSeconds builds the string from whole hours, minutes and seconds, omitting
// zero components: 604800 → 168h, 90 → 1m30s, 3601 → 1h1s
func formatWholeSeconds(total int64) string {
	if total == 0 {
		return "0s"
	}

	var b strings.Builder

	if hours := total / 3600; hours > 0 {
		b.WriteString(strconv.FormatInt(hours, 10))
		b.WriteByte('h')

		total %= 3600
	}

	if minutes := total / 60; minutes > 0 {
		b.WriteString(strconv.FormatInt(minutes, 10))
		b.WriteByte('m')

		total %= 60
	}

	if total > 0 {
		b.WriteString(strconv.FormatInt(total, 10))
		b.WriteByte('s')
	}

	return b.String()
}
