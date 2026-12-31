// Package format writes amounts and times the way Indonesian readers expect.
package format

import (
	"fmt"
	"strconv"
	"time"
)

var wib = time.FixedZone("WIB", 7*3600)

var months = [...]string{"Januari", "Februari", "Maret", "April", "Mei", "Juni", "Juli", "Agustus", "September", "Oktober", "November", "Desember"}

// Date turns epoch milliseconds into "1 Januari 2027", in WIB.
func Date(ms int64) string {
	t := time.UnixMilli(ms).In(wib)
	return fmt.Sprintf("%d %s %d", t.Day(), months[t.Month()-1], t.Year())
}

// DateTime turns epoch milliseconds into "1 Januari 2027, 01.30 WIB".
func DateTime(ms int64) string {
	return Date(ms) + time.UnixMilli(ms).In(wib).Format(", 15.04 WIB")
}

// Rupiah turns 150000 into "Rp 150.000", with a space that does not break.
func Rupiah(n int64) string {
	digits := strconv.FormatInt(n, 10)
	for i := len(digits) - 3; i > 0; i -= 3 {
		digits = digits[:i] + "." + digits[i:]
	}
	return "Rp\u00a0" + digits
}
