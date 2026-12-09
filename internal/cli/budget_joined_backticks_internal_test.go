package cli

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// sanitize removes the separator, so the backtick runs on both sides become
// one longer run and the fence around the log grows.
func TestLastBytesReportsFalseWhenOnlyTheMarkerFitsBeforeAMultibyteLastRune(t *testing.T) {
	for _, tc := range []struct{ name, separator, tail string }{
		{"carriage return, 3-byte end", "\r", "漢"},
		{"zero width space, 4-byte end", "\u200b", "🌱"},
		{"no separator, 3-byte end", "", "漢"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			log := strings.Repeat("```"+tc.separator+"``` ", 3) + tc.tail
			if tc.separator == "" {
				log = strings.Repeat("x", 60) + tc.tail
			}
			markerOnly := 0
			for limit := 1; limit <= 200; limit++ {
				body, ok := lastBytes(log, limit)
				if !ok {
					continue
				}
				_, after, found := strings.Cut(body, "bytes omitted …\n")
				if found && strings.Trim(after, "`\n") == "" {
					markerOnly++
					t.Errorf("limit %d: the body holds the marker and no log: %q", limit, body)
				}
			}
			require.Zero(t, markerOnly)
		})
	}
}
