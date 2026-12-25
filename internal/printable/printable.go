// Package printable says which characters of someone else's text are safe to
// show to an operator.
package printable

import "unicode"

// Unsafe reports runes that change how a terminal shows what follows
// (control characters, line and paragraph separators, bidi controls) and ones
// it shows as nothing, such as tag characters and zero-width spaces. An agent
// reads those, so the operator must see that they are there. It reports
// newlines and tabs too; text of several lines has to allow them itself.
func Unsafe(r rune) bool {
	switch {
	case r == '\u200c' || r == '\u200d':
		return false // joiners, needed by some scripts and by emoji
	case r < 32 || r >= 127 && r < 160 || r == '\u2028' || r == '\u2029':
		return true
	case r >= 0xe0100 && r <= 0xe01ef:
		return true // variation selectors no plain text needs
	}
	return unicode.In(r, unicode.Cf, unicode.Other_Default_Ignorable_Code_Point) &&
		!unicode.Is(unicode.Prepended_Concatenation_Mark, r) // format characters with a shape
}
