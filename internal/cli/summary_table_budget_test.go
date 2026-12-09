package cli_test

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func manyDeletedConfigMaps(count int) flateResult {
	changes := make([]string, count)
	for i := range changes {
		changes[i] = fmt.Sprintf(`{"status":"removed","apiVersion":"v1","kind":"ConfigMap","namespace":"apps","name":"cm-%04d","old":{"data":{"k":"v"}}}`, i)
	}
	return flateResult{stdout: `{"changes":[` + strings.Join(changes, ",") + `]}`}
}

var moreRows = regexp.MustCompile(`\n\+(\d+) more in the full report\n`)

// The summary table has no fixed size, so 6000 deleted rows made a comment of
// about 780 KB. The posted comment now keeps the most rows that fit the budget
// and ends the table with a "+N more" line. The full report keeps every row.
func TestSummaryTableIsShortenedToFitTheCommentBudget(t *testing.T) {
	code, dir, _, stderr := runOffline(t, manyDeletedConfigMaps(6000), nil, nil)
	require.Zero(t, code, stderr)
	comment := readFile(t, filepath.Join(dir, "comment.md"))
	full := readFile(t, filepath.Join(dir, "report-full.md"))
	require.LessOrEqual(t, len(comment), 60000)
	shown := strings.Count(comment, "| 🔴 deleted | ConfigMap |")
	require.Positive(t, shown)
	match := moreRows.FindStringSubmatch(comment)
	require.NotNil(t, match, comment[max(0, len(comment)-600):])
	require.Equal(t, fmt.Sprint(6000-shown), match[1])
	require.Equal(t, 6000, strings.Count(full, "| 🔴 deleted | ConfigMap |"))
	require.NotRegexp(t, moreRows, full)
	var data struct {
		Changes []json.RawMessage `json:"changes"`
	}
	require.NoError(t, json.Unmarshal([]byte(readFile(t, filepath.Join(dir, "changes.json"))), &data))
	require.Len(t, data.Changes, 6000)
}
