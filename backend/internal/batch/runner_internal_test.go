package batch

import (
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/clearset/backend/internal/api"
)

// M2: the failure reason is cut by characters, never inside a UTF-8 sequence.
func TestTruncateRunes(t *testing.T) {
	cases := []struct {
		name string
		in   string
		n    int
		want string
	}{
		{"short ascii unchanged", "abc", 10, "abc"},
		{"exact length unchanged", "abc", 3, "abc"},
		{"ascii cut", "abcdef", 4, "abcd"},
		{"multi-byte cut on a boundary", "₹₹₹₹", 2, "₹₹"},        // ₹ is 3 bytes
		{"mixed", "a₹b€c", 3, "a₹b"},                             // € is 3 bytes
		{"emoji kept whole", "x😀y", 2, "x😀"},                     // 😀 is 4 bytes
		{"invalid bytes replaced", "ab\xffcd", 10, "ab\uFFFDcd"}, // stray byte
		{"zero", "abc", 0, ""},
	}
	for _, c := range cases {
		got := truncateRunes(c.in, c.n)
		if got != c.want {
			t.Errorf("%s: truncateRunes(%q, %d) = %q, want %q", c.name, c.in, c.n, got, c.want)
		}
		if !utf8.ValidString(got) {
			t.Errorf("%s: result %q is not valid UTF-8", c.name, got)
		}
	}

	// The old code, s[:1000] on bytes, split a character here: 999 ASCII bytes
	// then a 3-byte rupee sign leaves 1 byte of it at position 999.
	s := strings.Repeat("a", 999) + "₹₹"
	if utf8.ValidString(s[:1000]) {
		t.Fatal("test setup: byte cut was expected to be invalid UTF-8")
	}
	got := truncateRunes(s, maxFailureReason)
	if !utf8.ValidString(got) || utf8.RuneCountInString(got) != 1000 || !strings.HasSuffix(got, "a₹") {
		t.Fatalf("got %d runes, valid=%v, suffix %q", utf8.RuneCountInString(got), utf8.ValidString(got), got[len(got)-4:])
	}
}

// M1: the sanitized text names the pass, the payment and a ref, never the cause.
func TestErrInternalIsSanitized(t *testing.T) {
	cause := errors.New(`ERROR: relation "accounts" secret detail (SQLSTATE 42P01)`)
	e := errInternal{pass: 2, paymentID: "p-1", ref: api.NewRef(), cause: cause}
	msg := e.Error()
	if strings.Contains(msg, "accounts") || strings.Contains(msg, "SQLSTATE") {
		t.Fatalf("raw cause leaked: %q", msg)
	}
	if !strings.HasPrefix(msg, "INTERNAL_ERROR: pass 2, payment p-1: unexpected error (ref "+e.ref+")") {
		t.Fatalf("message = %q", msg)
	}
	if len(e.ref) != 12 || !errors.Is(e, cause) {
		t.Fatalf("ref %q, unwraps to cause: %v", e.ref, errors.Is(e, cause))
	}
}
