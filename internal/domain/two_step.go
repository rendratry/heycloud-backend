package domain

// TwoStepLogin is the second login step of a superadmin or admin.
type TwoStepLogin struct {
	UserID                 int64  `db:"user_id"`
	EncryptedSecret        string `db:"encrypted_secret"`
	EncryptedRecoveryCodes string `db:"encrypted_recovery_codes"`
	LastPeriod             int64  `db:"last_period"`
	FailedAttempts         int    `db:"failed_attempts"`
	LockedUntil            int64  `db:"locked_until"`
	CreatedAt              int64  `db:"created_at"`
	UpdatedAt              int64  `db:"updated_at"`
}
