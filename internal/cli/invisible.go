package cli

import (
	"sort"
	"unicode"
)

// defaultIgnorable lists the Default_Ignorable_Code_Point property from
// DerivedCoreProperties.txt (Unicode 18.0.0), merged where two ranges touch.
// Go has no table for it. These code points have no visible glyph, so they let
// two different values look the same. The unassigned ones are included, because
// a later Unicode version may give them an invisible meaning.
var defaultIgnorable = [...]struct{ lo, hi rune }{
	{0x00AD, 0x00AD},
	{0x034F, 0x034F},
	{0x061C, 0x061C},
	{0x115F, 0x1160},
	{0x17B4, 0x17B5},
	{0x180B, 0x180F},
	{0x200B, 0x200F},
	{0x202A, 0x202E},
	{0x2060, 0x206F},
	{0x3164, 0x3164},
	{0xFE00, 0xFE0F},
	{0xFEFF, 0xFEFF},
	{0xFFA0, 0xFFA0},
	{0xFFF0, 0xFFF8},
	{0x1BCA0, 0x1BCA3},
	{0x1D173, 0x1D17A},
	{0xE0000, 0xE0FFF},
}

// invisible reports a rune that comment text must not carry. Cf covers bidi,
// zero-width, soft hyphen and invisible operators. Zl and Zp are the Unicode
// line and paragraph separators. Default_Ignorable_Code_Point adds the
// variation selectors, the combining grapheme joiner, the Hangul fillers and the
// unassigned tag range, which are outside those categories.
func invisible(r rune) bool {
	if unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp) {
		return true
	}
	i := sort.Search(len(defaultIgnorable), func(i int) bool { return defaultIgnorable[i].hi >= r })
	return i < len(defaultIgnorable) && defaultIgnorable[i].lo <= r
}
