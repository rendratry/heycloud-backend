package domain

// GitHubApp is Hey Cloud's own registration at GitHub.
type GitHubApp struct {
	AppID            int64  `db:"app_id" json:"app_id"`
	Slug             string `db:"slug" json:"slug"`
	Name             string `db:"name" json:"name"`
	Owner            string `db:"owner" json:"owner"`
	ClientID         string `db:"client_id" json:"-"`
	EncryptedSecrets string `db:"encrypted_secrets" json:"-"`
	CreatedAt        int64  `db:"created_at" json:"created_at"`
	LastEventAt      *int64 `db:"last_event_at" json:"last_event_at"`
}

// GitHubAccount is the account that a client connected.
type GitHubAccount struct {
	UserID          int64  `db:"user_id"`
	GitHubID        int64  `db:"github_id"`
	Login           string `db:"login"`
	EncryptedTokens string `db:"encrypted_tokens"`
	CreatedAt       int64  `db:"created_at"`
}
