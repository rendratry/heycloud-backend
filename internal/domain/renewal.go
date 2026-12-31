package domain

import "time"

const (
	day = 24 * time.Hour

	// RenewalGrace is how long a service keeps running after its renewal is due.
	RenewalGrace = 3 * day
	// RenewalMinNotice is the least time between a renewal invoice and its due
	// date, also when the term is over already.
	RenewalMinNotice = 3 * day
	// RenewalOpenFor is how long an overdue renewal can still be paid. After
	// that a client asks for a new one.
	RenewalOpenFor = 30 * day
)

// RenewalLead is how long before the end of a term its renewal is invoiced.
func RenewalLead(cycle string) time.Duration {
	if cycle == CycleYearly {
		return 30 * day
	}
	return 7 * day
}

// RenewalNotice is a message about an unpaid renewal. Each is sent once, in
// this order, and one that was missed is not sent afterwards.
type RenewalNotice int

const (
	NoticeNone    RenewalNotice = iota
	NoticeIssued                // the invoice exists
	NoticeSoon                  // 3 days left
	NoticeLastDay               // 1 day left
	NoticeOverdue               // the grace period has started
	NoticeCutOff                // the grace period is over
)

// NoticeAt returns the notice that fits an unpaid renewal at time now.
func NoticeAt(dueAt, now int64) RenewalNotice {
	left := time.Duration(dueAt-now) * time.Millisecond
	switch {
	case left < -RenewalGrace:
		return NoticeCutOff
	case left <= 0:
		return NoticeOverdue
	case left <= day:
		return NoticeLastDay
	case left <= 3*day:
		return NoticeSoon
	}
	return NoticeIssued
}
