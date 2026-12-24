package durationfmt

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestFormat checks the unified duration format: a compact Go duration notation
// without zero components, accepted by time.ParseDuration. Values from a second and above
// are rounded to milliseconds (nanoseconds from time.Since do not get into the contract),
// anything below a second is printed as is.
//
// Route: time.Duration -> Format -> a string in a manifest/config/log
func TestFormat(t *testing.T) {
	cases := []struct {
		name string
		in   time.Duration
		want string
		// rounded — the value is rounded to milliseconds: reading it back gives the rounded value
		rounded bool
	}{
		{name: "zero", in: 0, want: "0s"},
		{name: "seconds", in: 45 * time.Second, want: "45s"},
		{name: "minutes without zero seconds", in: time.Minute, want: "1m"},
		{name: "minutes and seconds", in: 90 * time.Second, want: "1m30s"},
		{name: "hours without zero minutes", in: 5 * time.Hour, want: "5h"},
		{name: "hours minutes seconds", in: time.Hour + 2*time.Minute + 3*time.Second, want: "1h2m3s"},
		{name: "hour and seconds only", in: time.Hour + time.Second, want: "1h1s"},
		{name: "week", in: 7 * 24 * time.Hour, want: "168h"},
		{name: "month", in: 30 * 24 * time.Hour, want: "720h"},
		{name: "milliseconds", in: 300 * time.Millisecond, want: "300ms"},
		{name: "fractional seconds", in: 1500 * time.Millisecond, want: "1.5s"},
		{name: "negative", in: -90 * time.Second, want: "-1m30s"},
		// Durations from time.Since used to come with nanoseconds
		// (`8.3993872s`) into the API, the result passport, and the Job duration_text.
		{
			name:    "nanoseconds are rounded to milliseconds",
			in:      8*time.Second + 399387200*time.Nanosecond,
			want:    "8.399s",
			rounded: true,
		},
		{name: "rounding up crosses a second", in: 1999600 * time.Microsecond, want: "2s", rounded: true},
		{name: "rounding up crosses a minute", in: 59999600 * time.Microsecond, want: "1m", rounded: true},
		// Below a second the fractional part is printed as is: these are measurements (a delivery attempt,
		// a Redis command), and microseconds there are a meaningful signal rather than noise (otherwise logs would give `0s`).
		{
			name: "sub-second keeps milliseconds",
			in:   12*time.Millisecond + 179108*time.Nanosecond,
			want: "12.179108ms",
		},
		{name: "microseconds stay raw", in: 42300 * time.Nanosecond, want: "42.3µs"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			formatted := Format(tc.in)
			assert.Equal(t, tc.want, formatted)

			// The canon must parse back with time.ParseDuration (flags, env, CRD)
			parsed, err := time.ParseDuration(formatted)
			require.NoError(t, err)

			want := tc.in
			if tc.rounded {
				want = want.Round(time.Millisecond)
			}

			assert.Equal(t, want, parsed)
		})
	}
}

// TestDays checks the day hint: it exists only for values divisible by a day
// starting from two days (168h -> 7d), because time.ParseDuration does not understand "d".
func TestDays(t *testing.T) {
	cases := []struct {
		in   time.Duration
		want string
	}{
		{in: 0, want: ""},
		{in: 47 * time.Hour, want: ""},
		{in: 48 * time.Hour, want: "2d"},
		{in: 49 * time.Hour, want: ""},
		{in: 7 * 24 * time.Hour, want: "7d"},
		{in: 30 * 24 * time.Hour, want: "30d"},
	}

	for _, tc := range cases {
		assert.Equal(t, tc.want, Days(tc.in), "duration %s", tc.in)
	}
}
