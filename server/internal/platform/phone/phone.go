// Package phone reads Ethiopian mobile numbers. The owner logs in with one,
// and people type it in several forms; all of them are stored and compared
// as one: +251 and nine digits.
package phone

import "strings"

// Normalize returns the number as +2519XXXXXXXX (or +2517XXXXXXXX), and
// false when s is not an Ethiopian mobile number.
//
// It accepts 0911234567, 911234567, 251911234567 and +251911234567, with
// spaces, dashes, dots or brackets anywhere.
func Normalize(s string) (string, bool) {
	var b strings.Builder
	for i, r := range strings.TrimSpace(s) {
		switch {
		case r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == '+' && i == 0:
			// The leading plus of the international form.
		case r == ' ' || r == '-' || r == '.' || r == '(' || r == ')':
		default:
			return "", false
		}
	}
	digits := b.String()

	switch {
	case len(digits) == 12 && strings.HasPrefix(digits, "251"):
		digits = digits[3:]
	case len(digits) == 10 && digits[0] == '0':
		digits = digits[1:]
	case len(digits) == 9:
	default:
		return "", false
	}
	// Mobile numbers start with 9 (Ethio Telecom) or 7 (Safaricom).
	if digits[0] != '9' && digits[0] != '7' {
		return "", false
	}
	return "+251" + digits, true
}
