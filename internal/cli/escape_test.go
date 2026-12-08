package cli_test

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCommentEscapesResourceName(t *testing.T) {
	code, dir, _, stderr := runOffline(t, flateResult{stdout: `{"changes":[{"status":"added","kind":"ConfigMap",
		"name":"**bold** <b>x</b> [click](https://evil.example/x) @octocat #1"}]}`}, nil, nil)
	require.Zero(t, code, stderr)
	comment := readFile(t, filepath.Join(dir, "comment.md"))
	row := "| 🟢 created | ConfigMap | `**bold** <b>x</b> [click](https://evil.example/x) @octocat #1` | Kustomization | added |"
	summary := "<summary>🟢 created ConfigMap **bold** &lt;b&gt;x&lt;/b&gt; [click](https:&#8203;//evil.example/x) @&#8203;octocat #&#8203;1</summary>"
	require.Contains(t, comment, row+"\n")
	require.Contains(t, comment, summary+"\n")
	outsideProtectedText := strings.NewReplacer(row, "", summary, "").Replace(comment)
	require.NotContains(t, outsideProtectedText, "<b>")
	require.NotContains(t, outsideProtectedText, "](")
	require.NotContains(t, outsideProtectedText, "@octocat")
}

func TestCommentContainsAnnotationAndChartValueMarkup(t *testing.T) {
	code, dir, _, stderr := runOffline(t, flateResult{stdout: `{"changes":[{"kind":"HelmRelease","name":"release",
		"old":{"metadata":{"annotations":{"note":"before"}},"spec":{"values":{"config":"before"}}},
		"new":{"metadata":{"annotations":{"note":"</details><script>alert(1)</script>"}},
		"spec":{"values":{"config":{"message":"\u001b[31mfirst\u001b[0m\n</details><script>alert(1)</script>","mode":"new"}}}}}]}`}, nil, nil)
	require.Zero(t, code, stderr)
	comment := readFile(t, filepath.Join(dir, "comment.md"))
	require.Equal(t, 1, strings.Count(comment, "\n<details>\n"))
	require.Equal(t, 1, strings.Count(comment, "\n</details>\n"))
	require.Equal(t, 1, strings.Count(comment, "\n#### "))
	require.Equal(t, 1, strings.Count(comment, "\n### Details\n"))
	yaml := "```diff\n+ message: \"\\u001b[31mfirst\\u001b[0m\\n</details><script>alert(1)</script>\"\n+ mode: new\n```"
	require.Contains(t, comment, yaml)
	require.Contains(t, strings.ReplaceAll(comment, yaml, ""), "+ `\"</details><script>alert(1)</script>\"`\n")
	require.NotContains(t, strings.NewReplacer(yaml, "", "`\"</details><script>alert(1)</script>\"`", "").Replace(comment), "<script>")
}

func TestCommentEscapesOwnerKindAndBase(t *testing.T) {
	base := "refs|\x60\n@user WwW.example.com :smile:"
	code, dir, _, stderr := runOffline(t, flateResult{stdout: `{"changes":[{"status":"added",
		"kind":"Kind|` + "\x60" + `\n@user","name":"app","parent":{"kind":"HelmRelease","name":"owner|` + "\x60" + `\nwww.example.com :smile:"}}]}`},
		[]string{"--base", base}, nil)
	require.Zero(t, code, stderr)
	comment := readFile(t, filepath.Join(dir, "comment.md"))
	require.Contains(t, comment, "\nBase ``refs|` @user WwW.example.com :smile:`` · offline\n")
	require.Contains(t, comment, "| 🟢 created | ``Kind\\|` @user`` | `app` | ``HelmRelease owner\\|` www.example.com :smile:`` | added |\n")
	require.Contains(t, comment, "\n#### ``HelmRelease owner|` www.example.com :smile:``\n")
	require.Contains(t, comment, "<summary>🟢 created Kind|` @&#8203;user app</summary>")
}

func TestCommentEscapesOneLineValues(t *testing.T) {
	code, dir, _, stderr := runOffline(t, flateResult{stdout: `{"changes":[{"kind":"HelmRelease","name":"app",
		"old":{"spec":{"chart":{"spec":{"version":"94.4.1"}},"values":{"image":"ghcr.io/x:1.11.1","target":"@user","site":"WWW.example.com","emoji":"a:smile:b"}}},
		"new":{"spec":{"chart":{"spec":{"version":"94.5.0"}},"values":{"image":"ghcr.io/x:1.11.2","target":"https://example.com","site":"okay","emoji":"okay"}}}}]}`}, nil, nil)
	require.Zero(t, code, stderr)
	comment := readFile(t, filepath.Join(dir, "comment.md"))
	require.Contains(t, comment, "target:\n- `\"@user\"`\n+ `\"https://example.com\"`\n")
	require.Contains(t, comment, "site:\n- `WWW.example.com`\n+ okay\n")
	require.Contains(t, comment, "emoji:\n- `\"a:smile:b\"`\n+ okay\n")
	require.Contains(t, comment, "chart version:\n- 94.4.1\n+ 94.5.0\n")
	require.Contains(t, comment, "image:\n- \"ghcr.io/x:1.11.1\"\n+ \"ghcr.io/x:1.11.2\"\n")
}

func TestCommentStripsInvisibleCharactersFromName(t *testing.T) {
	code, dir, _, stderr := runOffline(t, flateResult{stdout: `{"changes":[{"status":"added","kind":"ConfigMap",
		"name":"vi\u202esi\u200bble\u0000\u200f\u061c\u2069\ufeff\tname"}]}`}, nil, nil)
	require.Zero(t, code, stderr)
	comment := readFile(t, filepath.Join(dir, "comment.md"))
	require.Contains(t, comment, "| 🟢 created | ConfigMap | `visible name` | Kustomization | added |\n")
	require.Contains(t, comment, "<summary>🟢 created ConfigMap visible name</summary>")
	require.NotContains(t, comment, "&#8203;")
	require.Contains(t, readFile(t, filepath.Join(dir, "changes.json")), "vi\u202esi\u200bble")
}

func TestCommentKeepsBlockMarkersInDetailsAsText(t *testing.T) {
	code, dir, _, stderr := runOffline(t, flateResult{stdout: `{"changes":[{"kind":"HelmRelease","name":"app",
		"old":{"spec":{"values":{"1. label":"---"}}},
		"new":{"spec":{"values":{"1. label":"- nested list"}}}}]}`}, nil, nil)
	require.Zero(t, code, stderr)
	require.Contains(t, readFile(t, filepath.Join(dir, "comment.md")), "\n`1. label`:\n- `---`\n+ `- nested list`\n")
}

func TestCommentBreaksGitHubIssueAutolinks(t *testing.T) {
	code, dir, _, stderr := runOffline(t, flateResult{stdout: `{"changes":[{"status":"added","kind":"HelmRelease","name":"gh-1",
		"parent":{"kind":"HelmRelease","name":"GH-2"}}]}`}, nil, nil)
	require.Zero(t, code, stderr)
	comment := readFile(t, filepath.Join(dir, "comment.md"))
	require.Contains(t, comment, "<summary>🟢 created HelmRelease gh&#8203;-1</summary>\n")
	require.Contains(t, comment, "\n#### `HelmRelease GH-2`\n")
	require.NotContains(t, strings.ReplaceAll(comment, "`gh-1`", ""), "gh-1")
}

func TestCommentBreaksEmojiShortcodesInSummary(t *testing.T) {
	code, dir, _, stderr := runOffline(t, flateResult{stdout: `{"changes":[{"status":"added","kind":"Kind :smile: :+1:","name":"app"}]}`}, nil, nil)
	require.Zero(t, code, stderr)
	comment := readFile(t, filepath.Join(dir, "comment.md"))
	require.Contains(t, comment, "<summary>🟢 created Kind :&#8203;smile: :&#8203;+1: app</summary>\n")
}

func TestCommentShowsInvisibleCharacterDifferences(t *testing.T) {
	code, dir, _, stderr := runOffline(t, flateResult{stdout: `{"changes":[{"kind":"HelmRelease","name":"app",
		"old":{"spec":{"values":{"mark":"ab"}}},
		"new":{"spec":{"values":{"mark":"a\u200bb\u202e"}}}}]}`}, nil, nil)
	require.Zero(t, code, stderr)
	comment := readFile(t, filepath.Join(dir, "comment.md"))
	require.Contains(t, comment, "mark:\n- ab\n+ `\"a\\u200bb\\u202e\"`\n")
	require.NotContains(t, comment, "\u200b")
	require.NotContains(t, comment, "\u202e")
}

func TestCommentKeepsBareOrderedMarkerValueAsText(t *testing.T) {
	code, dir, _, stderr := runOffline(t, flateResult{stdout: `{"changes":[{"kind":"HelmRelease","name":"app",
		"old":{"spec":{"values":{"mark":"old"}}},
		"new":{"spec":{"values":{"mark":"1."}}}}]}`}, nil, nil)
	require.Zero(t, code, stderr)
	require.Contains(t, readFile(t, filepath.Join(dir, "comment.md")), "mark:\n- old\n+ `1.`\n")
}

func TestCommentStripsFormatAndLineSeparatorCharacters(t *testing.T) {
	code, dir, _, stderr := runOffline(t, flateResult{stdout: `{"changes":[{"status":"added","kind":"ConfigMap",
		"name":"a\u00adb\u2028c\u2029d\u2061e\u206af\udb40\udc41g\udb40\udc7fh"}]}`}, nil, nil)
	require.Zero(t, code, stderr)
	comment := readFile(t, filepath.Join(dir, "comment.md"))
	require.Contains(t, comment, "| 🟢 created | ConfigMap | `abcdefgh` | Kustomization | added |\n")
	require.Contains(t, comment, "<summary>🟢 created ConfigMap abcdefgh</summary>")
	for _, hidden := range []string{"\u00ad", "\u2028", "\u2029", "\u2061", "\u206a", "\U000e0041", "\U000e007f"} {
		require.NotContains(t, comment, hidden)
	}
}

func TestCommentShowsFormatCharactersInChangedValuesAsEscapes(t *testing.T) {
	code, dir, _, stderr := runOffline(t, flateResult{stdout: `{"changes":[{"kind":"HelmRelease","name":"app",
		"old":{"spec":{"values":{"mark":"ab"}}},
		"new":{"spec":{"values":{"mark":"a\u00adb\u2028\u2061\udb40\udc41"}}}}]}`}, nil, nil)
	require.Zero(t, code, stderr)
	comment := readFile(t, filepath.Join(dir, "comment.md"))
	require.Contains(t, comment, "mark:\n- ab\n+ `\"a\\u00adb\\u2028\\u2061\\udb40\\udc41\"`\n")
	for _, hidden := range []string{"\u00ad", "\u2028", "\u2061", "\U000e0041"} {
		require.NotContains(t, comment, hidden)
	}
}

func TestCommentPadsInlineCodeThatTouchesBackticksOrSpaces(t *testing.T) {
	for _, test := range []struct{ key, label string }{
		{"`", "`` ` ``"},
		{"`x", "`` `x ``"},
		{"x`", "`` x` ``"},
		{" x ", "`  x  `"},
	} {
		t.Run(test.key, func(t *testing.T) {
			key, err := json.Marshal(test.key)
			require.NoError(t, err)
			code, dir, _, stderr := runOffline(t, flateResult{stdout: `{"changes":[{"kind":"HelmRelease","name":"app",
				"old":{"spec":{"values":{` + string(key) + `:"old"}}},
				"new":{"spec":{"values":{` + string(key) + `:"new"}}}}]}`}, nil, nil)
			require.Zero(t, code, stderr)
			require.Contains(t, readFile(t, filepath.Join(dir, "comment.md")), "\n"+test.label+":\n- old\n+ new\n")
		})
	}
}

func TestChangesJSONKeepsRawControlCharacters(t *testing.T) {
	code, dir, _, stderr := runOffline(t, flateResult{stdout: `{"changes":[{"status":"added","kind":"ConfigMap","name":"a\u009bb"}]}`}, nil, nil)
	require.Zero(t, code, stderr)
	require.Contains(t, readFile(t, filepath.Join(dir, "changes.json")), "a\u009bb")
	require.NotContains(t, readFile(t, filepath.Join(dir, "comment.md")), "\u009b")
}
