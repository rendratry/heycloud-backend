package domain

import "time"

const (
	day = 24 * time.Hour

	renewalLead = 10 * day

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
// It is the same for every billing cycle.
func RenewalLead(_ string) time.Duration { return renewalLead }

// RenewalNotice is a message about an unpaid renewal. Each is sent once, in
// this order, and one that was missed is not sent afterwards.
type RenewalNotice int

const (
	NoticeNone    RenewalNotice = iota // too early, when a client asked for the invoice
	NoticeIssued                       // 10 days left
	NoticeSoon                         // 5 days left
	NoticeLastDay                      // 1 day left
	NoticeOverdue                      // due today, the grace period starts
	NoticeCutOff                       // the grace period is over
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
	case left <= 5*day:
		return NoticeSoon
	case left <= renewalLead:
		return NoticeIssued
	}
	return NoticeNone
}
