package phone

import "testing"

func TestNormalize(t *testing.T) {
	same := []string{
		"0911234567", "911234567", "251911234567", "+251911234567",
		" 0911 23 45 67 ", "+251 911 234 567", "+251-911-234-567", "(0911) 234.567",
	}
	for _, in := range same {
		if got, ok := Normalize(in); !ok || got != "+251911234567" {
			t.Errorf("Normalize(%q) = %q, %v; want +251911234567", in, got, ok)
		}
	}
	if got, ok := Normalize("0712345678"); !ok || got != "+251712345678" {
		t.Errorf("a Safaricom number = %q, %v", got, ok)
	}

	for _, bad := range []string{
		"", "   ", "1042", "M01", "0811234567", "091123456", "09112345678",
		"+1 202 555 0100", "0911234567x", "09+11234567", "++251911234567", "almaz@example.com",
	} {
		if got, ok := Normalize(bad); ok {
			t.Errorf("Normalize(%q) = %q, want it refused", bad, got)
		}
	}
}
