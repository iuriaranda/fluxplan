package cli

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// The log ends in a multibyte rune. When the room after the omitted-bytes
// marker is smaller than that rune, lastBytes must report false instead of
// returning a body that holds only the marker. In the first two cases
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

// Neither truncation note leaves room for a log body, but the long note fits.
// The posted comment is the header and the long note, so the fallback loop
// must try the notes in order, long note first.
func TestFitFailureKeepsTheLongNoteWhenNeitherNoteHoldsABody(t *testing.T) {
	limits := commentLimits{bytes: 160}
	long := "\n_Log truncated. The full output is in the full report._ See " + limits.reportLink() + ".\n"
	log := strings.Repeat("`", 30) + "漢" + strings.Repeat("`", 30) + strings.Repeat("漢", 40)
	posted, _ := limits.fitFailure(failureHeader, log)
	require.Equal(t, failureHeader+long, posted)
	require.LessOrEqual(t, len(posted), limits.bytes)
}
