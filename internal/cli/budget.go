package cli

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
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

func (limits commentLimits) fitReport(summary, fullSummary string, details []resourceDetail) (posted, full string) {
	link := limits.reportLink()
	full, _ = assembleReport(fullSummary, details, -1, link)
	if candidate, _ := assembleReport(summary, details, -1, link); len(candidate) <= limits.bytes {
		return candidate, full
	}
	if len(details) == 0 {
		return summary + fmt.Sprintf("\n_The summary exceeds the %d-byte comment budget. See %s._\n", limits.bytes, link), full
	}

	note := fmt.Sprintf("\n_Some diffs are shortened to keep the comment under %d bytes. The full report has every diff. See %s._\n", limits.bytes, link)
	omitted := "\n_The Details section was omitted to keep the comment short. See " + link + " for every diff._\n"
	// fitDetails checks the budget again after it adds the note, so the margin
	// is the only reserve that target needs.
	target := limits.bytes - commentMargin
	if len(summary) <= target {
		for capBytes := maxDetailBytes; capBytes >= minDetailBytes; capBytes /= 2 {
			if candidate, ok := fitDetails(summary, details, capBytes, target, limits.bytes, link, note); ok {
				return candidate, full
			}
		}
	}
	// The zero-cap fallback runs even when the summary is longer than target.
	// It keeps the 400-byte commentMargin, so the comment keeps room for later
	// sections. With the validation summary, a 1100-byte budget therefore omits
	// the Details section instead of showing an empty one.
	if candidate, ok := fitDetails(summary, details, 0, limits.bytes-commentMargin, limits.bytes, link, note); ok {
		return candidate, full
	}

	// Prefer the full notice, but never let it push a summary that fits over the budget.
	for _, tail := range []string{omitted, "\n_Details omitted. See " + link + "._\n", "\n_Details omitted._\n"} {
		if len(summary)+len(tail) <= limits.bytes {
			return summary + tail, full
		}
	}
	if len(summary) <= limits.bytes {
		return summary, full
	}
	return summary + omitted, full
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

func (limits commentLimits) fitFailure(header, output string) (posted, full string) {
	full = header + fence(output, "")
	if len(full) <= limits.bytes {
		return full, full
	}

	notes := []string{
		"\n_Log truncated. The full output is in the full report._ See " + limits.reportLink() + ".\n",
		"\n_Log truncated._\n",
	}
	for _, note := range notes {
		if len(header)+len(note) > limits.bytes {
			continue
		}
		room := limits.bytes - len(header) - len(note)
		if body, ok := headAndTail(output, room); ok {
			return header + body + note, full
		}
		// No whole line fits, as with one very long line. The end of the log
		// still shows the error.
		if body, ok := lastBytes(output, room); ok {
			return header + body + note, full
		}
	}
	for _, note := range notes {
		if len(header)+len(note) <= limits.bytes {
			return header + note, full
		}
	}
	if len(header) <= limits.bytes {
		return header, full
	}
	headline, _, _ := strings.Cut(header, "\n")
	return clipBytes(headline+"\n", limits.bytes), full
}

// headAndTail fences the first and last lines of output, with a marker for the
// lines in between. It fits in limit bytes or reports false.
func headAndTail(output string, limit int) (string, bool) {
	// Measure the text that fence prints: invalid bytes grow into 3-byte U+FFFD.
	text := strings.TrimRightFunc(sanitize(output, true), unicode.IsSpace)
	lines := strings.Split(text, "\n")
	ticks := backticks(text, 3)
	room := limit - (2*len(ticks) + 3)
	// The marker is the same length for any count up to the total line count.
	marker := func(omitted int) string {
		if omitted == 1 {
			return "… 1 line omitted …"
		}
		return fmt.Sprintf("… %d lines omitted …", omitted)
	}
	room -= len(marker(len(lines))) + 1
	if room < 0 {
		return "", false
	}
	headRoom := room / 3
	head, headUsed := 0, 0
	for head < len(lines) && headUsed+len(lines[head])+1 <= headRoom {
		headUsed += len(lines[head]) + 1
		head++
	}
	// Head room that the first lines leave unused goes to the tail.
	tailRoom := room - headUsed
	tail, used := 0, 0
	for tail < len(lines)-head && used+len(lines[len(lines)-1-tail])+1 <= tailRoom {
		used += len(lines[len(lines)-1-tail]) + 1
		tail++
	}
	omitted := len(lines) - head - tail
	// Without a tail the end of the log would be lost, so lastBytes takes over.
	if omitted <= 0 || tail == 0 {
		return "", false
	}
	kept := append(append(append([]string{}, lines[:head]...), marker(omitted)), lines[len(lines)-tail:]...)
	body := fence(strings.Join(kept, "\n"), "")
	return body, len(body) <= limit
}

// lastBytes fences the end of output, cut on a character boundary, after a
// marker for the bytes before it. It fits in limit bytes or reports false.
func lastBytes(output string, limit int) (string, bool) {
	// Measure the text that fence prints: invalid bytes grow into 3-byte U+FFFD.
	text := strings.TrimRightFunc(sanitize(output, true), unicode.IsSpace)
	ticks := backticks(text, 3)
	// The marker counts at most len(text) bytes, so its longest form is reserved.
	room := limit - (2*len(ticks) + 3) - len(fmt.Sprintf("… %d bytes omitted …", len(text))) - 1
	if room <= 0 {
		return "", false
	}
	start := max(0, len(text)-room)
	for start < len(text) && !utf8.RuneStart(text[start]) {
		start++
	}
	// The end of the log is a multibyte character that does not fit, so only the
	// marker would remain. Report false and let the earlier fallback apply.
	if start == len(text) {
		return "", false
	}
	if start == 0 {
		return fence(text, ""), len(fence(text, "")) <= limit
	}
	body := fence(fmt.Sprintf("… %d bytes omitted …\n%s", start, text[start:]), "")
	return body, len(body) <= limit
}

// clipBytes cuts text to at most limit bytes without splitting a rune.
func clipBytes(text string, limit int) string {
	end := 0
	for i := range text {
		if i > limit {
			break
		}
		end = i
	}
	if len(text) <= limit {
		return text
	}
	return text[:end]
}
