package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Match CSI, terminal control strings, and other ESC sequences.
var ansiEscape = regexp.MustCompile("\x1b(?:\\[[0-?]*[ -/]*[@-~]|\\][^\x07\x1b]*(?:\x07|\x1b\\\\)|[PX^_][^\x1b]*\x1b\\\\|[ -/]*[0-~])")

func writeReports(dir, output string, failed bool) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	comment := "# fluxplan report\n\nRender check: passed\n"
	status := "ok"
	if failed {
		status = "failed"
		output = ansiEscape.ReplaceAllString(output, "")
		longest, run := 2, 0
		for _, char := range output {
			if char == '`' {
				run++
				longest = max(longest, run)
			} else {
				run = 0
			}
		}
		fence := strings.Repeat("`", longest+1)
		if !strings.HasSuffix(output, "\n") {
			output += "\n"
		}
		comment = "## ❌ Render check failed\n\n" + fence + "\n" + output + fence + "\n"
	}
	for _, file := range []struct{ name, content string }{
		{"comment.md", comment},
		{"report-full.md", comment},
		{"changes.json", fmt.Sprintf("{\"status\":%q,\"changes\":[]}\n", status)},
	} {
		if err := os.WriteFile(filepath.Join(dir, file.name), []byte(file.content), 0o644); err != nil {
			return err
		}
	}
	return nil
}
