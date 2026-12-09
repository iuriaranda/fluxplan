package cli

import (
	"testing"
	"unicode"

	"github.com/stretchr/testify/require"
)

// The code points next to a range stay visible, so a range that is too wide
// fails here. A neighbour that another rule already strips is skipped.
func TestSanitizeKeepsTheNeighboursOfIgnorableRanges(t *testing.T) {
	for _, lo := range []rune{0x00AD, 0x034F, 0x061C, 0x115F, 0x17B4, 0x180B, 0x200B, 0x202A, 0x2060, 0x3164, 0xFE00, 0xFEFF, 0xFFA0, 0xFFF0, 0x1BCA0, 0x1D173, 0xE0000} {
		for _, r := range []rune{lo - 1} {
			if unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp) {
				continue
			}
			require.Equal(t, string(r), sanitize(string(r), true), "U+%04X", r)
		}
	}
	for _, hi := range []rune{0x00AD, 0x034F, 0x061C, 0x1160, 0x17B5, 0x180F, 0x200F, 0x202E, 0x206F, 0x3164, 0xFE0F, 0xFEFF, 0xFFA0, 0xFFF8, 0x1BCA3, 0x1D17A, 0xE0FFF} {
		r := hi + 1
		if unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp) {
			continue
		}
		require.Equal(t, string(r), sanitize(string(r), true), "U+%04X", r)
	}
}
