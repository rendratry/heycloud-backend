package totp

import (
	"testing"
	"time"
)

// The last six digits of the test vectors in RFC 6238, appendix B.
func TestCode(t *testing.T) {
	secret := encoding.EncodeToString([]byte("12345678901234567890"))
	for at, want := range map[int64]string{59: "287082", 1111111109: "081804", 1234567890: "005924", 20000000000: "353130"} {
		if got, err := Code(secret, Period(time.Unix(at, 0))); err != nil || got != want {
			t.Errorf("at %d: got %s, want %s (%v)", at, got, want, err)
		}
	}
}

func TestMatch(t *testing.T) {
	secret, now := NewSecret(), time.Unix(1_800_000_000, 0)
	current := Period(now)
	for offset, want := range map[int64]bool{-2: false, -1: true, 0: true, 1: true, 2: false} {
		code, _ := Code(secret, current+offset)
		if period, ok, err := Match(secret, code, now, 0); ok != want || ok && period != current+offset || err != nil {
			t.Errorf("offset %d: got %d %v %v", offset, period, ok, err)
		}
		if _, ok, _ := Match(secret, code, now, current+offset); ok {
			t.Errorf("offset %d: a used code was accepted again", offset)
		}
	}
	if _, ok, _ := Match(secret, "", now, 0); ok {
		t.Error("an empty code was accepted")
	}
}

func TestURI(t *testing.T) {
	want := "otpauth://totp/Hey%20Cloud:a%2Fb@heycloud.id?secret=ABC&issuer=Hey%20Cloud"
	if got := URI("Hey Cloud", "a/b@heycloud.id", "ABC"); got != want {
		t.Errorf("got %s", got)
	}
}
