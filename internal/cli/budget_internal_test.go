package cli

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/require"
)

const noteReport = "`report-full.md` in the workflow artifact"

func detailsOf(count, bodyBytes int) []resourceDetail {
	details := make([]resourceDetail, count)
	for i := range details {
		details[i] = resourceDetail{
			header: fmt.Sprintf("<details>\n<summary>detail %d</summary>\n\n", i),
			body:   strings.Repeat("a line of the diff\n", bodyBytes/19),
		}
	}
	return details
}

// A shortened comment keeps 400 bytes of room for later sections: the part
// before the notice stays within the budget minus the margin. The notice itself
// always fits the budget, also when a long report URL makes it longer than the
// margin.
func TestFitReportKeepsTheMarginAndTheNotice(t *testing.T) {
	summary := strings.Repeat("s", 900)
	for _, url := range []string{"", "https://example.com/" + strings.Repeat("a", 700)} {
		limits := commentLimits{reportURL: url}
		shortened := 0
		for budget := 1500; budget <= 16000; budget += 53 {
			limits.bytes = budget
			posted, _ := limits.fitReport(summary, summary, detailsOf(12, 3000))
			require.LessOrEqual(t, len(posted), budget, "budget %d", budget)
			noteAt := strings.Index(posted, "\n_Some diffs are shortened")
			if noteAt < 0 {
				continue
			}
			shortened++
			require.LessOrEqual(t, noteAt, budget-400, "url %d budget %d", len(url), budget)
			require.True(t, strings.HasSuffix(posted, "._\n"))
		}
		require.Greater(t, shortened, 10, "the sweep must reach the shortened comment")
	}
}

func TestFitReportWithoutDetailsSaysTheSummaryIsTooLong(t *testing.T) {
	summary := strings.Repeat("s", 500)
	posted, full := commentLimits{bytes: 300}.fitReport(summary, summary, nil)
	require.Equal(t, summary+"\n_The summary exceeds the 300-byte comment budget. See "+noteReport+"._\n", posted)
	require.Equal(t, summary, full)
}

func TestFitReportFallbacks(t *testing.T) {
	summary := strings.Repeat("s", 1000)
	details := detailsOf(3, 3000)
	link := noteReport
	full := "\n_The Details section was omitted to keep the comment short. See " + link + " for every diff._\n"
	short := "\n_Details omitted. See " + link + "._\n"
	bare := "\n_Details omitted._\n"
	for _, tc := range []struct {
		name   string
		budget int
		want   string
	}{
		{"the full notice fits", len(summary) + len(full), summary + full},
		{"the notice with the link fits", len(summary) + len(full) - 1, summary + short},
		{"the bare notice fits", len(summary) + len(short) - 1, summary + bare},
		{"no notice fits", len(summary) + len(bare) - 1, summary},
		{"the summary alone is over the budget", len(summary) - 1, summary + full},
	} {
		t.Run(tc.name, func(t *testing.T) {
			posted, fullReport := commentLimits{bytes: tc.budget}.fitReport(summary, summary, details)
			require.Equal(t, tc.want, posted)
			require.Contains(t, fullReport, "### Details")
		})
	}
}

func TestFitFailureFallbacks(t *testing.T) {
	header := "## ❌ Render check failed\n\n`flate test` exited 7.\n\n"
	output := "first\nsecond\nthird\n"
	limits := commentLimits{reportURL: "https://example.com/report"}
	long := "\n_Log truncated. The full output is in the full report._ See " + limits.reportLink() + ".\n"
	short := "\n_Log truncated._\n"
	for _, tc := range []struct {
		name   string
		budget int
		want   string
	}{
		{"the short notice replaces a long one that does not fit", len(header) + len(short), header + short},
		{"the header alone", len(header) + len(short) - 1, header},
		{"the first line of the header when the header does not fit", len(header) - 1, "## ❌ Render check failed\n"},
		{"the header is clipped inside the first line", 14, "## ❌ Render "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			limits.bytes = tc.budget
			posted, full := limits.fitFailure(header, output)
			require.Equal(t, tc.want, posted)
			require.Equal(t, header+fence(output, ""), full)
		})
	}
	t.Run("the long notice is preferred when it fits", func(t *testing.T) {
		limits.bytes = len(header) + len(long) + 40
		posted, _ := limits.fitFailure(header, strings.Repeat("a\n", 100))
		require.True(t, strings.HasSuffix(posted, long))
	})
}

func TestClipBytesDoesNotSplitARune(t *testing.T) {
	for _, tc := range []struct {
		text  string
		limit int
		want  string
	}{
		{"## ❌ x", 0, ""},
		{"## ❌ x", 3, "## "},
		{"## ❌ x", 4, "## "},
		{"## ❌ x", 5, "## "},
		{"## ❌ x", 6, "## ❌"},
		{"a🌱b", 4, "a"},
		{"a🌱b", 5, "a🌱"},
		{"short", 10, "short"},
		{"short", 5, "short"},
		{"", 3, ""},
	} {
		t.Run(fmt.Sprintf("%q/%d", tc.text, tc.limit), func(t *testing.T) {
			got := clipBytes(tc.text, tc.limit)
			require.Equal(t, tc.want, got)
			require.True(t, utf8.ValidString(got))
		})
	}
}

func TestFitFailureClipsTheHeadlineOnACharacterBoundary(t *testing.T) {
	header := "## ❌ Render check failed\n\n`flate test` exited 7.\n\n"
	for budget := 0; budget <= 12; budget++ {
		posted, _ := commentLimits{bytes: budget}.fitFailure(header, "boom\n")
		require.LessOrEqual(t, len(posted), budget, "budget %d", budget)
		require.True(t, utf8.ValidString(posted), "budget %d: %q", budget, posted)
		require.True(t, strings.HasPrefix("## ❌ Render check failed\n", posted), "budget %d: %q", budget, posted)
	}
}

// One very long line has no lines to drop, so the last bytes of it are kept.
func TestFitFailureKeepsTheTailOfASingleLongLine(t *testing.T) {
	header := "## ❌ Render check failed\n\n`flate test` exited 7.\n\n"
	line := strings.Repeat("漢", 3000) + " error: the real cause"
	for _, tc := range []struct {
		name, url string
		budget    int
	}{
		{"short link", "https://example.com/report", 600},
		{"tight", "https://example.com/report", 220},
		{"a long report URL uses most of the budget", "https://example.com/" + strings.Repeat("a", 500), 800},
	} {
		t.Run(tc.name, func(t *testing.T) {
			posted, full := commentLimits{bytes: tc.budget, reportURL: tc.url}.fitFailure(header, line)
			require.LessOrEqual(t, len(posted), tc.budget)
			require.True(t, utf8.ValidString(posted))
			require.Contains(t, posted, "error: the real cause\n```\n")
			require.Regexp(t, `\n… [0-9]+ bytes omitted …\n`, posted)
			require.Contains(t, full, line)
			require.Equal(t, 0, strings.Count(posted, "```")%2)
		})
	}
	t.Run("the tail starts on a character boundary", func(t *testing.T) {
		for budget := 160; budget < 190; budget++ {
			posted, _ := commentLimits{bytes: budget}.fitFailure(header, strings.Repeat("🌱", 500)+"end")
			require.LessOrEqual(t, len(posted), budget)
			require.True(t, utf8.ValidString(posted), "budget %d", budget)
		}
	})
	t.Run("a log that fits is shown whole", func(t *testing.T) {
		posted, _ := commentLimits{bytes: 5000}.fitFailure(header, "short error\n")
		require.Contains(t, posted, "short error")
		require.NotContains(t, posted, "omitted")
	})
}

// Head room that the first lines do not use goes to the tail.
func TestHeadAndTailPassesUnusedHeadRoomToTheTail(t *testing.T) {
	lines := []string{"first"}
	for i := range 30 {
		lines = append(lines, fmt.Sprintf("line %02d %s", i, strings.Repeat("x", 40)))
	}
	output := strings.Join(lines, "\n") + "\n"
	// The room is 447 bytes, so the head may use 149. It keeps "first" and the
	// next two lines, 104 bytes, and leaves 45 unused. The tail then has 343
	// bytes, which hold 7 lines of 49 bytes. Two thirds of the room, 298 bytes,
	// would hold only 6.
	body, ok := headAndTail(output, 447+2*3+3+len("… 31 lines omitted …")+1)
	require.True(t, ok)
	require.Regexp(t, `^`+"```"+`\nfirst\nline 00 x+\nline 01 x+\n… 21 lines omitted …\n`, body)
	require.Len(t, regexp.MustCompile(`(?m)^line [0-9]{2} `).FindAllString(body, -1), 2+7, body)
	require.Contains(t, body, "line 29 ")
	require.Contains(t, body, "line 23 ")
	require.NotContains(t, body, "line 22 ")
}

func TestLastBytesShowsAWholeLogThatFits(t *testing.T) {
	body, ok := lastBytes("short error\n", 500)
	require.True(t, ok)
	require.Equal(t, fence("short error", ""), body)
	_, ok = lastBytes("short error\n", 10)
	require.False(t, ok)
}
