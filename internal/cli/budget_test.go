package cli_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/iuriaranda/fluxplan/internal/cli"
	"github.com/stretchr/testify/require"
)

func budgetDiff(t *testing.T, value string, lines int) (flateResult, string) {
	t.Helper()
	huge := strings.Repeat(value+"\n", lines) + "end-of-full-value"
	encoded, err := json.Marshal(huge)
	require.NoError(t, err)
	return flateResult{stdout: fmt.Sprintf(`{"changes":[
		{"status":"changed","kind":"ConfigMap","name":"large","old":{"data":{"value":"before"}},"new":{"data":{"value":%s}}},
		{"status":"added","kind":"ConfigMap","name":"small","new":{"data":{"key":"added"}}},
		{"status":"removed","kind":"ConfigMap","name":"gone","old":{"data":{"key":"removed"}}}
	],"suppressed":[{"count":1,"reason":"fixture finding"}]}`, encoded)}, string(encoded)
}

func TestHugeDiffKeepsSummaryAndFullReport(t *testing.T) {
	diff, fullValue := budgetDiff(t, "configuration line", 5000)
	code, dir, stdout, stderr := runOffline(t, diff, []string{"--full"}, nil)
	require.Zero(t, code, stderr)
	comment := readFile(t, filepath.Join(dir, "comment.md"))
	full := readFile(t, filepath.Join(dir, "report-full.md"))
	require.LessOrEqual(t, len(comment), 60000)
	require.Contains(t, comment, "**1 created / 1 changed / 1 deleted**")
	for _, row := range []string{"large", "small", "gone"} {
		require.Contains(t, comment, "| ConfigMap | "+"`"+row+"`"+" |")
	}
	require.Contains(t, comment, "fixture finding")
	require.Contains(t, comment, "### Cluster")
	require.NotContains(t, comment, "### Live checks")
	require.True(t, strings.Contains(full, fullValue), "full report is missing the complete value")
	require.NotContains(t, full, "_Diff truncated.")
	require.Equal(t, full, stdout)
}

func TestTruncatedDiffLinksToFullReport(t *testing.T) {
	diff, _ := budgetDiff(t, "configuration line", 5000)
	for _, test := range []struct {
		name      string
		args, env []string
		link      string
	}{
		{name: "artifact fallback", link: "`report-full.md` in the workflow artifact"},
		{name: "URL from environment", env: []string{"FLUXPLAN_REPORT_URL=https://example.com/env"}, link: "[full report](<https://example.com/env>)"},
		{name: "URL flag wins", args: []string{"--report-url", "https://example.com/flag"}, env: []string{"FLUXPLAN_REPORT_URL=https://example.com/env"}, link: "[full report](<https://example.com/flag>)"},
	} {
		t.Run(test.name, func(t *testing.T) {
			code, dir, _, stderr := runOffline(t, diff, test.args, test.env)
			require.Zero(t, code, stderr)
			comment := readFile(t, filepath.Join(dir, "comment.md"))
			require.Contains(t, comment, "_Diff truncated. Full diff: "+test.link+"._")
			require.Contains(t, comment, "_Some diffs are shortened to keep the comment under 60000 bytes.")
			require.True(t, strings.HasSuffix(comment, test.link+"._\n"))
		})
	}
}

func TestCommentBudgetCountsUTF8Bytes(t *testing.T) {
	var changes []string
	for index := range 10 {
		changes = append(changes, fmt.Sprintf(`{"status":"changed","kind":"ConfigMap","name":"unicode-%d","old":{},"new":{"data":{"value":%q}}}`,
			index, strings.Repeat("漢字🌱", 700)))
	}
	diff := flateResult{stdout: `{"changes":[` + strings.Join(changes, ",") + `]}`}
	code, dir, _, stderr := runOffline(t, diff, nil, nil)
	require.Zero(t, code, stderr)
	full := readFile(t, filepath.Join(dir, "report-full.md"))
	comment := readFile(t, filepath.Join(dir, "comment.md"))
	require.Less(t, utf8.RuneCountInString(full), 60000)
	require.Greater(t, len(full), 60000)
	require.LessOrEqual(t, len(comment), 60000)
	require.True(t, utf8.ValidString(comment))
	require.Contains(t, comment, "### Details")
}

func longFencedDiff(t *testing.T) flateResult {
	t.Helper()
	item := strings.Repeat("漢🌱", 12) + " ````` backticks"
	values := make(map[string]string, 200)
	for i := range 200 {
		values[fmt.Sprintf("key-%03d", i)] = item
	}
	encoded, err := json.Marshal(values)
	require.NoError(t, err)
	return flateResult{stdout: fmt.Sprintf(`{"changes":[{"status":"changed","kind":"ConfigMap","name":"large","old":{},"new":{"data":%s}}]}`, encoded)}
}

func requireBalancedFences(t *testing.T, markdown string) {
	t.Helper()
	var open string
	count := 0
	for _, line := range strings.Split(markdown, "\n") {
		if open != "" {
			if line == open {
				open = ""
			}
		} else if strings.HasPrefix(line, "```") {
			open = strings.TrimRight(line, "abcdefghijklmnopqrstuvwxyz")
			count++
		}
	}
	require.Positive(t, count)
	require.Empty(t, open)
}

func TestTruncatedDiffClosesFence(t *testing.T) {
	code, dir, _, stderr := runOffline(t, longFencedDiff(t), []string{"--max-comment-bytes", "6000"}, nil)
	require.Zero(t, code, stderr)
	comment := readFile(t, filepath.Join(dir, "comment.md"))
	require.Contains(t, comment, "``````yaml\n")
	require.Contains(t, comment, "backticks")
	require.Contains(t, comment, "\n``````\n\n_Diff truncated.")
	requireBalancedFences(t, comment)
}

func TestSmallCommentBudget(t *testing.T) {
	for _, test := range []struct {
		budget string
		diff   flateResult
		want   string
	}{
		{"3000", longFencedDiff(t), "_Diff truncated."},
		{"1100", longFencedDiff(t), "_The Details section was omitted to keep the comment short."},
	} {
		t.Run(test.budget, func(t *testing.T) {
			code, dir, _, stderr := runOffline(t, test.diff, []string{"--max-comment-bytes", test.budget}, nil)
			require.Zero(t, code, stderr)
			comment := readFile(t, filepath.Join(dir, "comment.md"))
			require.Contains(t, comment, "| ConfigMap | `large` |")
			if test.budget == "1100" {
				require.NotContains(t, comment, "### Details")
			} else {
				require.Contains(t, comment, "### Details")
			}
			require.Contains(t, comment, test.want)
			budget, err := strconv.Atoi(test.budget)
			require.NoError(t, err)
			require.LessOrEqual(t, len(comment), budget)
		})
	}
}

// When even a summary table with no rows does not fit the budget, the comment
// drops the table rows and says how many rows are in the full report. It can
// still be over the budget, because the fixed parts alone are.
func TestTinyBudgetDropsTheSummaryTableRows(t *testing.T) {
	diff, _ := budgetDiff(t, "configuration line", 5000)
	code, dir, _, stderr := runOffline(t, diff, []string{"--max-comment-bytes", "500"}, nil)
	require.Zero(t, code, stderr)
	comment := readFile(t, filepath.Join(dir, "comment.md"))
	full := readFile(t, filepath.Join(dir, "report-full.md"))
	summary, _, found := strings.Cut(full, "\n### Details\n")
	require.True(t, found)
	require.Greater(t, len(summary), 500)
	require.Contains(t, comment, "\n+3 more in the full report\n")
	require.NotContains(t, comment, "| ConfigMap | `large` |")
	require.Contains(t, full, "| ConfigMap | `large` |")
	require.Less(t, len(comment), len(summary))
	require.NotContains(t, comment, "### Details")
	require.Contains(t, comment, "Details section was omitted")
	require.Contains(t, comment, "`report-full.md` in the workflow artifact")
}

func TestCommentBudgetEnvironmentPrecedence(t *testing.T) {
	diff := longFencedDiff(t)
	for _, test := range []struct {
		name  string
		args  []string
		value string
	}{
		{name: "environment sets budget", value: "3000"},
		{name: "flag wins over environment", args: []string{"--max-comment-bytes=3000"}, value: "500"},
		{name: "flag wins over invalid environment", args: []string{"--max-comment-bytes=3000"}, value: "invalid"},
	} {
		t.Run(test.name, func(t *testing.T) {
			code, dir, _, stderr := runOffline(t, diff, test.args, []string{"FLUXPLAN_MAX_COMMENT_BYTES=" + test.value})
			require.Zero(t, code, stderr)
			comment := readFile(t, filepath.Join(dir, "comment.md"))
			require.Contains(t, comment, "### Details")
			require.Contains(t, comment, "under 3000 bytes")
			require.LessOrEqual(t, len(comment), 3000)
		})
	}
}

func TestInvalidCommentBudgetIsUsageError(t *testing.T) {
	for _, value := range []string{"0", "-1", "invalid"} {
		t.Run(value, func(t *testing.T) {
			for _, fromEnv := range []bool{false, true} {
				var args, env []string
				want := "max-comment-bytes"
				if fromEnv {
					env = []string{"FLUXPLAN_MAX_COMMENT_BYTES=" + value}
					want = "FLUXPLAN_MAX_COMMENT_BYTES must be a positive integer"
				} else {
					args = []string{"--max-comment-bytes=" + value}
				}
				code, dir, stdout, stderr := runOffline(t, flateResult{stdout: "{}"}, args, env)
				require.Equal(t, 2, code, stderr)
				require.Contains(t, stderr, want)
				require.Empty(t, stdout)
				for _, name := range []string{"comment.md", "report-full.md", "changes.json"} {
					require.NoFileExists(t, filepath.Join(dir, name))
				}
			}
		})
	}
}

func TestFailureLogRespectsCommentBudget(t *testing.T) {
	log := "first error\n" + strings.Repeat("context 漢🌱\n", 5000) + "last error\n"
	fake := newFakeFlate(t, "", log, 7)
	dir := t.TempDir()
	var stdout, stderr bytes.Buffer
	args := []string{"--flate", fake.path, "--path", fixtureRepo(t), "--output-dir", dir,
		"--max-comment-bytes", "3000", "--report-url", "https://example.com/report"}
	require.Equal(t, 1, cli.Run(args, nil, &stdout, &stderr), stderr.String())
	comment := readFile(t, filepath.Join(dir, "comment.md"))
	full := readFile(t, filepath.Join(dir, "report-full.md"))
	require.LessOrEqual(t, len(comment), 3000)
	headline, _, _ := strings.Cut(comment, "\n")
	require.Equal(t, "## ❌ Render check failed", headline)
	require.Contains(t, comment, "first error\ncontext 漢🌱\n")
	require.Contains(t, comment, "\nlast error\n```\n")
	require.Contains(t, comment, "_Log truncated. The full output is in the full report._")
	require.Contains(t, comment, "[full report](<https://example.com/report>)")
	requireBalancedFences(t, comment)
	require.True(t, strings.Contains(full, log), "full report is missing the complete log")
	require.NotContains(t, full, "_Log truncated.")
	require.Equal(t, comment, stdout.String())
}

func TestSmallDiffProducesIdenticalReports(t *testing.T) {
	diff, _ := budgetDiff(t, "configuration line", 1)
	code, dir, stdout, stderr := runOffline(t, diff, nil, nil)
	require.Zero(t, code, stderr)
	comment := readFile(t, filepath.Join(dir, "comment.md"))
	require.Equal(t, comment, readFile(t, filepath.Join(dir, "report-full.md")))
	require.Equal(t, comment, stdout)
	require.Contains(t, comment, "end-of-full-value")
	require.NotContains(t, comment, "_Diff truncated.")
	require.NotContains(t, comment, "_Some diffs are shortened")
}

func manyConfigMaps(count int) flateResult {
	var changes []string
	for i := range count {
		changes = append(changes, fmt.Sprintf(`{"status":"added","kind":"ConfigMap","name":"cm-%04d","new":{"data":{"k":"v"}}}`, i))
	}
	return flateResult{stdout: `{"changes":[` + strings.Join(changes, ",") + `]}`}
}

func TestReportThatFitsTheBudgetKeepsDetails(t *testing.T) {
	code, dir, _, stderr := runOffline(t, manyConfigMaps(363), nil, nil)
	require.Zero(t, code, stderr)
	comment := readFile(t, filepath.Join(dir, "comment.md"))
	full := readFile(t, filepath.Join(dir, "report-full.md"))
	require.Greater(t, len(full), 59600, "fixture should sit between the budget minus the margin and the budget")
	require.LessOrEqual(t, len(full), 60000)
	require.Equal(t, full, comment)
	require.Contains(t, comment, "### Details")
	require.NotContains(t, comment, "Details section was omitted")
}

func TestOmittedNoteFitsLongReportURL(t *testing.T) {
	diff, _ := budgetDiff(t, "configuration line", 5000)
	_, dir, _, _ := runOffline(t, diff, nil, nil)
	summary, _, found := strings.Cut(readFile(t, filepath.Join(dir, "report-full.md")), "\n### Details\n")
	require.True(t, found)
	budget := len(summary) + 200
	url := "https://example.com/" + strings.Repeat("a", 900)
	code, dir, _, stderr := runOffline(t, diff, []string{"--max-comment-bytes", strconv.Itoa(budget), "--report-url", url}, nil)
	require.Zero(t, code, stderr)
	comment := readFile(t, filepath.Join(dir, "comment.md"))
	require.LessOrEqual(t, len(comment), budget)
	require.True(t, strings.HasPrefix(comment, summary))
	require.NotContains(t, comment, "### Details")
}

func failureComment(t *testing.T, log string, budget int) (comment, full string) {
	t.Helper()
	fake := newFakeFlate(t, "", log, 7)
	dir := t.TempDir()
	var stdout, stderr bytes.Buffer
	args := []string{"--flate", fake.path, "--path", fixtureRepo(t), "--output-dir", dir,
		"--max-comment-bytes", strconv.Itoa(budget), "--report-url", "https://example.com/report"}
	require.Equal(t, 1, cli.Run(args, nil, &stdout, &stderr), stderr.String())
	return readFile(t, filepath.Join(dir, "comment.md")), readFile(t, filepath.Join(dir, "report-full.md"))
}

func TestFailureCommentHonoursTinyBudgets(t *testing.T) {
	log := "first error\n" + strings.Repeat("context\n", 500) + "last error\n"
	for _, budget := range []int{400, 250, 160, 100, 40, 10} {
		t.Run(strconv.Itoa(budget), func(t *testing.T) {
			comment, full := failureComment(t, log, budget)
			require.LessOrEqual(t, len(comment), budget)
			require.True(t, utf8.ValidString(comment))
			require.Contains(t, full, "last error")
			if budget >= 100 {
				require.True(t, strings.HasPrefix(comment, "## ❌ Render check failed\n"))
			}
		})
	}
}

func TestFailureLogKeepsHeadAndTail(t *testing.T) {
	log := "first error\n" + strings.Repeat("context 漢🌱\n", 5000) + "last error\n"
	comment, full := failureComment(t, log, 3000)
	require.LessOrEqual(t, len(comment), 3000)
	require.Contains(t, comment, "first error\ncontext")
	require.Contains(t, comment, "context 漢🌱\nlast error\n```\n")
	require.Regexp(t, `\n… [0-9]+ lines? omitted …\n`, comment)
	require.Contains(t, comment, "_Log truncated.")
	requireBalancedFences(t, comment)
	require.True(t, strings.Contains(full, log), "full report is missing the complete log")
}

func TestClippedDiffIgnoresInlineCodeThatStartsWithBackticks(t *testing.T) {
	long := strings.Repeat("x", 9000)
	diff := flateResult{stdout: `{"changes":[{"status":"changed","kind":"ConfigMap","name":"app",
		"old":{"data":{}},"new":{"data":{"a":"` + "```x```" + `","b":"` + long + `"}}}]}`}
	code, dir, _, stderr := runOffline(t, diff, []string{"--max-comment-bytes", "5000"}, nil)
	require.Zero(t, code, stderr)
	comment := readFile(t, filepath.Join(dir, "comment.md"))
	require.Contains(t, comment, "_Diff truncated.")
	require.Contains(t, comment, "```x```")
	require.NotContains(t, comment, "\n````\n", "inline code was mistaken for a fence and closed")
}

func TestFailureLogOfOneLongLineKeepsItsEnd(t *testing.T) {
	log := strings.Repeat("漢", 4000) + " error: the real cause\n"
	for _, budget := range []int{3000, 600, 300} {
		t.Run(strconv.Itoa(budget), func(t *testing.T) {
			comment, full := failureComment(t, log, budget)
			require.LessOrEqual(t, len(comment), budget)
			require.True(t, utf8.ValidString(comment))
			require.Contains(t, comment, "error: the real cause\n```\n")
			require.Regexp(t, `\n… [0-9]+ bytes omitted …\n`, comment)
			require.Contains(t, full, log)
		})
	}
}

func TestFailureLogKeepsTheEndWhenNoTailLineFits(t *testing.T) {
	log := "short first\n" + strings.Repeat("y", 3000) + " error: real cause\n"
	comment, full := failureComment(t, log, 400)
	require.LessOrEqual(t, len(comment), 400)
	require.Contains(t, comment, "error: real cause\n```\n")
	requireBalancedFences(t, comment)
	require.Contains(t, full, log)
}

func TestFailureLogBudgetCountsReplacedInvalidBytes(t *testing.T) {
	t.Run("head and tail", func(t *testing.T) {
		log := "first error\n" + strings.Repeat("\xff\xff\xff\xff\xff\xff\xff\xff\n", 300) + "last error\n"
		comment, _ := failureComment(t, log, 1000)
		require.LessOrEqual(t, len(comment), 1000)
		require.Contains(t, comment, "first error\n")
		require.Contains(t, comment, "last error\n```\n")
		require.True(t, utf8.ValidString(comment))
	})
	t.Run("one long line", func(t *testing.T) {
		log := strings.Repeat("\xff", 4000) + " error: cause\n"
		comment, _ := failureComment(t, log, 600)
		require.LessOrEqual(t, len(comment), 600)
		require.Contains(t, comment, "error: cause\n```\n")
		require.True(t, utf8.ValidString(comment))
	})
}
