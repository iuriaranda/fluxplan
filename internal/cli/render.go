package cli

import (
	"fmt"
	"html"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

func renderReport(r report, limits commentLimits) (posted, full string) {
	var details []resourceDetail
	var out strings.Builder
	out.WriteString("## fluxplan report\n\nRender check: passed\n\n")
	writePlaceholderReport(&out, r.Placeholders)
	validationAt := out.Len()
	out.WriteString("### Rendered diff\n\n")
	if r.LiveDiffWarning != "" {
		fmt.Fprintf(&out, "⚠️ %s\n\n", r.LiveDiffWarning)
	}
	switch {
	case r.Base == "" && r.LiveDiff == nil:
		out.WriteString("Skipped: no base revision was given (`--base` or FLUXPLAN_BASE).\n")
	default:
		writeDiffHeader(&out, r)
		counts := make(map[action]int)
		for _, row := range r.Changes {
			counts[row.Action]++
		}
		if liveWithoutBase(r) {
			// A count of zero would claim that nothing is deleted.
			fmt.Fprintf(&out, "**%d created / %d changed / deletions not shown**\n\n", counts[created], counts[changed])
		} else {
			fmt.Fprintf(&out, "**%d created / %d changed / %d deleted**\n\n", counts[created], counts[changed], counts[deleted])
		}
		if r.LiveDiff != nil {
			out.WriteString(r.LiveDiff.markdown())
		}
		if r.SecretWarning != "" {
			fmt.Fprintf(&out, "⚠️ %s\n\n", r.SecretWarning)
		}
		if len(r.Changes) > 0 {
			out.WriteString("| | Kind | Namespace/Name | Owner | What changed |\n| --- | --- | --- | --- | --- |\n")
			for _, row := range r.Changes {
				name := inlineCode(resourceName(row.Namespace, row.Name))
				fmt.Fprintf(&out, "| %s | %s | %s | %s | %s |\n",
					actionLabel(row.Action), cell(plain(row.Kind)), cell(name), cell(plain(row.Owner.heading())), cell(plain(row.WhatChanged)))
			}
		}
		if len(r.Changes) == 0 {
			if liveWithoutBase(r) {
				out.WriteString("No created or changed objects. Deletions are not shown, so this is not a statement that nothing will be pruned.\n")
			} else if r.LiveDiff != nil && r.LiveDiff.DeletionsFromInventories {
				out.WriteString("No changes. The cluster already matches the rendered objects, and every object in the Flux inventories is still in the head.\n")
			} else if r.LiveDiff != nil {
				out.WriteString("No changes. The cluster already matches the rendered objects, and the base comparison has no deletions.\n")
			} else {
				out.WriteString("No rendered changes. Kustomizations and HelmReleases render the same as the base branch.\n")
			}
		}
	}
	if r.Base != "" && len(r.Suppressed) > 0 {
		out.WriteByte('\n')
		for _, entry := range r.Suppressed {
			fmt.Fprintf(&out, "⚠️ %d entries withheld for %s: %s\n", entry.Count,
				plain(entry.Parent.label()), plain(entry.Reason))
		}
	}
	summary := out.String()
	live := r.Live.markdown()
	if len(r.Changes) > 0 {
		var lastOwner string
		for _, row := range r.Changes {
			if isSecretRow(row) || row.identityOnly {
				continue
			}
			var header strings.Builder
			label := row.Owner.heading()
			if len(details) == 0 || label != lastOwner {
				fmt.Fprintf(&header, "\n#### %s\n", plain(label))
				lastOwner = label
			}
			summary := actionLabel(row.Action) + " " + row.Kind + " " + resourceName(row.Namespace, row.Name)
			fmt.Fprintf(&header, "<details>\n<summary>%s</summary>\n\n", summaryText(summary))
			details = append(details, resourceDetail{header.String(), resourceDiff(row)})
		}
	}
	// Validation findings are failures, so they take their room first. The
	// shortest rollout section stays reserved for the rollout counts.
	validation, commentFindings, fullFindings := renderValidation(r.Validation, limits.bytes-len(summary)-len(live)-len(renderRollout(r, 0)))
	prefix, suffix := summary[:validationAt]+validation, summary[validationAt:]
	room := limits.bytes - len(prefix) - len(commentFindings) - len(suffix) - len(live)
	postedSummary := prefix + commentFindings + suffix + fitRollout(r, room) + live
	fullSummary := prefix + fullFindings + suffix + renderRollout(r, rolloutFullLimit) + live
	return limits.fitReport(postedSummary, fullSummary, details)
}

// writeDiffHeader says where the diff comes from and what it leaves out.
func writeDiffHeader(out *strings.Builder, r report) {
	if r.LiveDiff == nil {
		fmt.Fprintf(out, "Base %s · offline\n\n", inlineCode(r.Base))
	} else {
		fmt.Fprintf(out, "Live diff against the cluster at %s.", inlineCode(r.Live.host))
		switch {
		case r.LiveDiff.DeletionsFromInventories && r.LiveDiff.NoInventoryTotal > 0:
			out.WriteString(" Deletions and Secret rows come from the Flux inventories, except for owners that have no inventory.")
		case r.LiveDiff.DeletionsFromInventories:
			out.WriteString(" Deletions and Secret rows come from the Flux inventories.")
		case r.LiveDiff.NoFluxOwner && r.Base != "":
			fmt.Fprintf(out, " The head renders no Flux owner, so no inventory was compared. Deletions and Secret rows come from the offline comparison with base %s.", inlineCode(r.Base))
		case r.LiveDiff.NoFluxOwner:
			out.WriteString(" The head renders no Flux owner, so no inventory was compared. Deletions are not shown. Pass `--base` (or FLUXPLAN_BASE) to list them from the base comparison.")
		case r.Base != "":
			fmt.Fprintf(out, " Deletions and Secret rows come from the offline comparison with base %s, because the Flux inventories could not be read (%s).",
				inlineCode(r.Base), plain(r.LiveDiff.DeletionsUnavailable))
		default:
			fmt.Fprintf(out, " Deletions are not shown, because the Flux inventories could not be read (%s). Pass `--base` (or FLUXPLAN_BASE) to list them from the base comparison.",
				plain(r.LiveDiff.DeletionsUnavailable))
		}
		out.WriteString("\n\n")
	}
	if slices.ContainsFunc(r.Changes, isSecretRow) {
		out.WriteString("CustomResourceDefinitions are not in this diff. Secrets are listed by name only, and Secret value changes are never shown. ")
	} else {
		out.WriteString("Secrets and CustomResourceDefinitions are not in this diff. ")
	}
	out.WriteString("Checksum annotations and Helm chart metadata are omitted.")
	if r.LiveDiff != nil {
		out.WriteString(" Live objects are compared as the cluster would store them.")
	}
	out.WriteString("\n\n")
}

// liveWithoutBase is a live diff with nothing to take deletions from.
func liveWithoutBase(r report) bool {
	return r.LiveDiff != nil && r.Base == "" && !r.LiveDiff.DeletionsFromInventories
}

func actionLabel(a action) string {
	return map[action]string{created: "🟢", changed: "🟡", deleted: "🔴"}[a] + " " + string(a)
}

func resourceDiff(row change) string {
	if row.Action != changed {
		return fence(yamlValue(row.manifest, 0), "yaml")
	}
	var parts []string
	for _, e := range row.Edits {
		path := shortPath(e.Path)
		label := detailText(path)
		switch e.Change {
		case "added":
			parts = append(parts, label+": added\n"+valueBlock(e.New, ""))
		case "removed":
			parts = append(parts, label+": removed\n"+valueBlock(e.Old, ""))
		default:
			parts = append(parts, label+":\n"+valueBlock(e.Old, "- ")+valueBlock(e.New, "+ "))
		}
	}
	return strings.Join(parts, "\n")
}

// GitHub turns these into mentions, references, links, issue autolinks and emoji.
var summaryTrigger = regexp.MustCompile(`[@#]|://|(?i:www)\.|:[A-Za-z0-9_+-]+:|(?i:\bgh-)[0-9]`)

func summaryText(text string) string {
	text = summaryTrigger.ReplaceAllStringFunc(sanitize(text, false), func(trigger string) string {
		switch trigger[0] {
		case ':':
			return ":\u200b" + trigger[1:]
		case 'w', 'W':
			return trigger[:3] + "\u200b" + trigger[3:]
		case 'g', 'G':
			return trigger[:2] + "\u200b" + trigger[2:]
		}
		return trigger + "\u200b"
	})
	return strings.ReplaceAll(html.EscapeString(text), "\u200b", "&#8203;")
}

func sanitize(text string, multiline bool) string {
	text = strings.ReplaceAll(ansiEscape.ReplaceAllString(text, ""), "\r\n", "\n")
	return strings.Map(func(r rune) rune {
		switch r {
		case '\n', '\t':
			if multiline {
				return r
			}
			return ' '
		case '\r':
			if !multiline {
				return ' '
			}
			return -1
		}
		if invisible(r) {
			return -1
		}
		return r
	}, text)
}

func cell(text string) string {
	return strings.ReplaceAll(text, "|", "\\|")
}

var issueAutolink = regexp.MustCompile(`(?i)\bgh-[0-9]`)

var shortcode = regexp.MustCompile(`:[A-Za-z0-9_+-]+:`)

func plain(text string) string {
	text = sanitize(text, false)
	if safeText(text) {
		return text
	}
	return inlineCode(text)
}

// Details can put untrusted text at the start of a block or list item.
var blockMarker = regexp.MustCompile(`^(?:- |[0-9]{1,9}\. |[0-9]{1,9}\.$|[- ]+$)`)

func detailText(text string) string {
	rendered := plain(text)
	if blockMarker.MatchString(rendered) {
		return inlineCode(rendered)
	}
	return rendered
}

func safeText(text string) bool {
	if text == "" || strings.HasPrefix(text, " ") || strings.HasSuffix(text, " ") ||
		strings.Contains(text, "://") || strings.Contains(strings.ToLower(text), "www.") || shortcode.MatchString(text) ||
		issueAutolink.MatchString(text) {
		return false
	}
	for _, r := range text {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune(" .,/:;-=\"'", r) {
			return false
		}
	}
	return true
}

func backticks(text string, minimum int) string {
	longest, run := minimum-1, 0
	for _, char := range text {
		if char == '`' {
			run++
			longest = max(longest, run)
		} else {
			run = 0
		}
	}
	return strings.Repeat("`", longest+1)
}

func inlineCode(text string) string {
	text = sanitize(text, false)
	ticks := backticks(text, 1)
	if strings.HasPrefix(text, "`") || strings.HasSuffix(text, "`") || (strings.HasPrefix(text, " ") && strings.HasSuffix(text, " ")) {
		text = " " + text + " "
	}
	return ticks + text + ticks
}

func fence(text, language string) string {
	text = sanitize(text, true)
	ticks := backticks(text, 3)
	if !strings.HasSuffix(text, "\n") {
		text += "\n"
	}
	return ticks + language + "\n" + text + ticks + "\n"
}
