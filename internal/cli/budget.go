package cli

import (
	"fmt"
	"strings"
)

const (
	defaultCommentBytes = 60000
	maxDetailBytes      = 8000
	minDetailBytes      = 250
	commentMargin       = 400
)

type commentLimits struct {
	bytes     int
	reportURL string
}

func (limits commentLimits) reportLink() string {
	if limits.reportURL == "" {
		return "`report-full.md` in the workflow artifact"
	}
	return "[full report](<" + limits.reportURL + ">)"
}

type resourceDetail struct {
	header, body string
}

func (limits commentLimits) fitReport(summary string, details []resourceDetail) (posted, full string) {
	link := limits.reportLink()
	full, _ = assembleReport(summary, details, -1, link)
	if len(details) == 0 {
		if len(summary) <= limits.bytes {
			return full, full
		}
		return summary + fmt.Sprintf("\n_The summary exceeds the %d-byte comment budget. See %s._\n", limits.bytes, link), full
	}

	note := fmt.Sprintf("\n_Some diffs are shortened to keep the comment under %d bytes. The full report has every diff. See %s._\n", limits.bytes, link)
	target := limits.bytes - commentMargin
	if len(summary) <= target {
		for capBytes := maxDetailBytes; capBytes >= minDetailBytes; capBytes /= 2 {
			if candidate, ok := fitDetails(summary, details, capBytes, target, limits.bytes, link, note); ok {
				return candidate, full
			}
		}
		if candidate, ok := fitDetails(summary, details, 0, target, limits.bytes, link, note); ok {
			return candidate, full
		}
	}

	return summary + "\n_The Details section was omitted to keep the comment short. See " + link + " for every diff._\n", full
}

func fitDetails(summary string, details []resourceDetail, capBytes, target, budget int, link, note string) (string, bool) {
	candidate, shortened := assembleReport(summary, details, capBytes, link)
	if len(candidate) > target {
		return "", false
	}
	if shortened {
		candidate += note
	}
	return candidate, len(candidate) <= budget
}

func assembleReport(summary string, details []resourceDetail, capBytes int, link string) (string, bool) {
	var out strings.Builder
	out.WriteString(summary)
	if len(details) > 0 {
		out.WriteString("\n### Details\n")
	}
	shortened := false
	for _, detail := range details {
		out.WriteString(detail.header)
		body := detail.body
		if capBytes >= 0 && len(body) > capBytes {
			if capBytes == 0 {
				body = "_Diff omitted to keep the comment short. Full diff: " + link + "._\n"
			} else {
				body = clipMarkdown(body, capBytes) + "\n_Diff truncated. Full diff: " + link + "._\n"
			}
			shortened = true
		}
		out.WriteString(body)
		out.WriteString("\n</details>\n")
	}
	return out.String(), shortened
}

// clipMarkdown keeps complete lines and reserves space for the closing fence
// whenever the retained prefix ends inside a fenced block.
func clipMarkdown(body string, limit int) string {
	var fence, closing string
	end, offset := 0, 0
	for line := range strings.SplitSeq(body, "\n") {
		offset += len(line) + 1
		if offset > limit || offset > len(body) {
			break
		}
		ticks := len(line) - len(strings.TrimLeft(line, "`"))
		switch {
		case fence == "" && ticks >= 3 && !strings.Contains(line[ticks:], "`"):
			fence = line[:ticks]
		case fence != "" && ticks >= len(fence) && strings.TrimSpace(line[ticks:]) == "":
			fence = ""
		}
		if fence == "" {
			end, closing = offset, ""
		} else if offset+len(fence)+1 <= limit {
			end, closing = offset, fence
		}
	}
	if closing != "" {
		return body[:end] + closing + "\n"
	}
	return body[:end]
}

func (limits commentLimits) fitFailure(header, log string) (posted, full string) {
	full = header + log
	if len(full) <= limits.bytes {
		return full, full
	}

	note := "\n_Log truncated. The full output is in the full report._ See " + limits.reportLink() + ".\n"
	logLimit := limits.bytes - len(header) - max(commentMargin, len(note))
	return header + clipMarkdown(log, logLimit) + note, full
}
