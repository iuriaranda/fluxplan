package cli_test

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/stretchr/testify/require"
)

// Each range of Default_Ignorable_Code_Point from DerivedCoreProperties.txt
// (Unicode 18.0.0), merged where two ranges touch. The list is written out here
// on purpose: a test that read the production table would still pass after a
// range was removed from it.
var defaultIgnorableRanges = []struct {
	name   string
	lo, hi rune
}{
	{"soft hyphen", 0x00AD, 0x00AD},
	{"combining grapheme joiner", 0x034F, 0x034F},
	{"Arabic letter mark", 0x061C, 0x061C},
	{"Hangul choseong and jungseong fillers", 0x115F, 0x1160},
	{"Khmer inherent vowels", 0x17B4, 0x17B5},
	{"Mongolian variation selectors and vowel separator", 0x180B, 0x180F},
	{"zero-width characters and direction marks", 0x200B, 0x200F},
	{"bidi embeddings and overrides", 0x202A, 0x202E},
	{"word joiner to nominal digit shapes", 0x2060, 0x206F},
	{"Hangul filler", 0x3164, 0x3164},
	{"variation selectors 1 to 16", 0xFE00, 0xFE0F},
	{"byte order mark", 0xFEFF, 0xFEFF},
	{"halfwidth Hangul filler", 0xFFA0, 0xFFA0},
	{"reserved before the interlinear annotations", 0xFFF0, 0xFFF8},
	{"shorthand format controls", 0x1BCA0, 0x1BCA3},
	{"musical symbol format controls", 0x1D173, 0x1D17A},
	{"tag range, including unassigned code points", 0xE0000, 0xE0FFF},
}

func escapeOf(r rune) string {
	if r > 0xffff {
		high, low := utf16.EncodeRune(r)
		return fmt.Sprintf(`\u%04x\u%04x`, high, low)
	}
	return fmt.Sprintf(`\u%04x`, r)
}

func TestCommentStripsDefaultIgnorableCodePoints(t *testing.T) {
	for _, tc := range defaultIgnorableRanges {
		t.Run(tc.name, func(t *testing.T) {
			// The first, the middle and the last code point of the range.
			runes := []rune{tc.lo, tc.lo + (tc.hi-tc.lo)/2, tc.hi}
			var hidden, escapes strings.Builder
			for _, r := range runes {
				hidden.WriteRune(r)
				escapes.WriteString(escapeOf(r))
			}
			name, err := json.Marshal("a" + hidden.String() + "b")
			require.NoError(t, err)
			value, err := json.Marshal("a" + hidden.String() + "b")
			require.NoError(t, err)
			code, dir, _, stderr := runOffline(t, flateResult{stdout: `{"changes":[
				{"status":"added","kind":"ConfigMap","name":` + string(name) + `},
				{"kind":"HelmRelease","name":"app","old":{"spec":{"values":{"mark":"ab"}}},"new":{"spec":{"values":{"mark":` + string(value) + `}}}}]}`}, nil, nil)
			require.Zero(t, code, stderr)
			comment := readFile(t, filepath.Join(dir, "comment.md"))
			require.Contains(t, comment, "| 🟢 created | ConfigMap | `ab` |")
			require.Contains(t, comment, "<summary>🟢 created ConfigMap ab</summary>")
			require.Contains(t, comment, "mark:\n- ab\n+ `\"a"+escapes.String()+"b\"`\n")
			for _, r := range runes {
				require.NotContains(t, comment, string(r), "U+%04X", r)
			}
		})
	}
}
