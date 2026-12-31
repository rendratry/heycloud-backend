package domain

const (
	EmailQueued = "queued"
	EmailSent   = "sent"
	EmailFailed = "failed"
)

type Email struct {
	ID               int64   `db:"id"`
	DedupeKey        *string `db:"dedupe_key"`
	Recipient        string  `db:"recipient"`
	Subject          string  `db:"subject"`
	EncryptedContent *string `db:"encrypted_content"` // removed once sent or given up
	Status           string  `db:"status"`
	Attempts         int     `db:"attempts"`
	NextAttemptAt    int64   `db:"next_attempt_at"`
	ExpiresAt        int64   `db:"expires_at"`
	LastError        string  `db:"last_error"`
	SentAt           *int64  `db:"sent_at"`
	CreatedAt        int64   `db:"created_at"`
}
