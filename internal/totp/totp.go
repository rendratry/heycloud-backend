// Package totp makes the six-digit codes of authenticator apps (RFC 6238).
package totp

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1" //nolint:gosec // what authenticator apps support
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"fmt"
	"net/url"
	"time"
)

const periodSeconds = 30

var encoding = base32.StdEncoding.WithPadding(base32.NoPadding)

// NewSecret returns 160 random bits in base32, the form people can type.
func NewSecret() string {
	raw := make([]byte, 20)
	rand.Read(raw) //nolint:errcheck // never fails
	return encoding.EncodeToString(raw)
}

// Period counts the 30 second periods since 1970.
func Period(at time.Time) int64 { return at.Unix() / periodSeconds }

func Code(secret string, period int64) (string, error) {
	key, err := encoding.DecodeString(secret)
	if err != nil {
		return "", fmt.Errorf("totp: %w", err)
	}
	mac := hmac.New(sha1.New, key)
	mac.Write(binary.BigEndian.AppendUint64(nil, uint64(period)))
	sum := mac.Sum(nil)
	offset := sum[len(sum)-1] & 15
	n := binary.BigEndian.Uint32(sum[offset:]) & 0x7fffffff
	return fmt.Sprintf("%06d", n%1_000_000), nil
}

// Match returns the period of a code. It also accepts the period before and the
// one after, because clocks differ, but only periods later than after.
func Match(secret, code string, now time.Time, after int64) (period int64, ok bool, err error) {
	for _, p := range []int64{Period(now), Period(now) - 1, Period(now) + 1} {
		want, err := Code(secret, p)
		if err != nil {
			return 0, false, err
		}
		if p > after && subtle.ConstantTimeCompare([]byte(want), []byte(code)) == 1 {
			return p, true, nil
		}
	}
	return 0, false, nil
}

// URI is what the QR code for the app holds.
func URI(issuer, account, secret string) string {
	return "otpauth://totp/" + url.PathEscape(issuer) + ":" + url.PathEscape(account) +
		"?secret=" + secret + "&issuer=" + url.PathEscape(issuer)
}
