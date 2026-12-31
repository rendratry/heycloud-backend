package domain

// Incident is a time during which a server or a website did not answer.
type Incident struct {
	ID     int64 `db:"id" json:"id"`
	NodeID int64 `db:"vps_node_id" json:"vps_node_id"`
	// DeploymentID is nil when the whole server is down.
	DeploymentID *int64 `db:"deployment_id" json:"deployment_id"`
	// Reason is shown to staff, in Indonesian.
	Reason    string `db:"reason" json:"reason"`
	StartedAt int64  `db:"started_at" json:"started_at"`
	EndedAt   *int64 `db:"ended_at" json:"ended_at"`
	// IsRecovered is false when it ended because we stopped watching.
	IsRecovered bool `db:"is_recovered" json:"is_recovered"`
}
