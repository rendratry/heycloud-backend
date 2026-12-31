package domain

import (
	"testing"
	"time"
)

func TestNoticeAt(t *testing.T) {
	due := time.Date(2027, 1, 31, 10, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		before time.Duration
		want   RenewalNotice
	}{
		{10*day + time.Minute, NoticeNone}, {10 * day, NoticeIssued}, {5*day + time.Minute, NoticeIssued}, {5 * day, NoticeSoon}, {25 * time.Hour, NoticeSoon},
		{day, NoticeLastDay}, {time.Minute, NoticeLastDay}, {0, NoticeOverdue}, {-3 * day, NoticeOverdue}, {-3*day - time.Minute, NoticeCutOff},
	} {
		if got := NoticeAt(due.UnixMilli(), due.Add(-c.before).UnixMilli()); got != c.want {
			t.Errorf("%v before the due date: got %d, want %d", c.before, got, c.want)
		}
	}
}
