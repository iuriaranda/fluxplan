package cli

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const failureHeader = "## ❌ Render check failed\n\n`flate test` exited 7.\n\n"

func TestFitFailureTriesTheShortNoteWhenTheLongNoteLeavesNoRoom(t *testing.T) {
	limits := commentLimits{bytes: 170, reportURL: "https://example.com/report"}
	log := "first line\n" + strings.Repeat("middle line\n", 30) + "error: real cause 🌱\n"
	posted, _ := limits.fitFailure(failureHeader, log)
	require.LessOrEqual(t, len(posted), limits.bytes)
	require.Contains(t, posted, "🌱", "the short note leaves room for the end of the log")
}

func TestFitFailureKeepsTheHeaderWhenNoNoteFits(t *testing.T) {
	limits := commentLimits{bytes: 60}
	posted, _ := limits.fitFailure(failureHeader, "error: real cause\n")
	require.Equal(t, failureHeader, posted)
}
