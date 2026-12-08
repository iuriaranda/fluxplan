package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
)

// Match CSI, terminal control strings, and other ESC sequences.
var ansiEscape = regexp.MustCompile("\x1b(?:\\[[0-?]*[ -/]*[@-~]|\\][^\x07\x1b]*(?:\x07|\x1b\\\\)|[PX^_][^\x1b]*\x1b\\\\|[ -/]*[0-~])")

func failureReport(command string, code int, output string, limits commentLimits) (posted, full string) {
	header := fmt.Sprintf("## ❌ Render check failed\n\n`%s` exited %d.\n\n", command, code)
	return limits.fitFailure(header, fence(output, ""))
}

type reportFiles struct {
	comment, full, changes []byte
}

func writeReports(dir, comment, full string, result report) (reportFiles, error) {
	data, err := json.Marshal(result)
	if err != nil {
		return reportFiles{}, err
	}
	files := reportFiles{comment: []byte(comment), full: []byte(full), changes: append(data, '\n')}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return reportFiles{}, err
	}
	for _, file := range []struct {
		name    string
		content []byte
	}{
		{"comment.md", files.comment},
		{"report-full.md", files.full},
		{"changes.json", files.changes},
	} {
		if err := os.WriteFile(filepath.Join(dir, file.name), file.content, 0o644); err != nil {
			return reportFiles{}, err
		}
	}
	return files, nil
}
