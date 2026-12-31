package domain

const (
	TicketOpen     = "open"     // waits for staff
	TicketAnswered = "answered" // waits for the client
	TicketClosed   = "closed"

	// MaxActiveTickets is how many tickets a client can have that are not closed.
	MaxActiveTickets = 10
)

// Ticket is a support conversation between one client and staff.
type Ticket struct {
	ID           int64  `db:"id" json:"id"`
	UserID       int64  `db:"user_id" json:"user_id"`
	DeploymentID *int64 `db:"deployment_id" json:"deployment_id"`
	Subject      string `db:"subject" json:"subject"`
	Category     string `db:"category" json:"category"`
	Status       string `db:"status" json:"status"`
	// WaitingSince is the first client message without an answer.
	WaitingSince   *int64 `db:"waiting_since" json:"waiting_since"`
	IsClientUnread bool   `db:"is_client_unread" json:"is_client_unread"`
	LastMessageAt  int64  `db:"last_message_at" json:"last_message_at"`
	CreatedAt      int64  `db:"created_at" json:"created_at"`
	UpdatedAt      int64  `db:"updated_at" json:"updated_at"`
}

type TicketMessage struct {
	ID        int64  `db:"id" json:"id"`
	TicketID  int64  `db:"ticket_id" json:"-"`
	UserID    int64  `db:"user_id" json:"-"`
	IsStaff   bool   `db:"is_staff" json:"is_staff"`
	Body      string `db:"body" json:"body"`
	CreatedAt int64  `db:"created_at" json:"created_at"`
}

// Receive updates the ticket for a new message. A message on a closed ticket
// opens it again.
func (t *Ticket) Receive(m TicketMessage) {
	t.LastMessageAt = m.CreatedAt
	if m.IsStaff {
		t.Status, t.WaitingSince, t.IsClientUnread = TicketAnswered, nil, true
		return
	}
	if t.Status != TicketOpen {
		t.Status, t.WaitingSince = TicketOpen, &m.CreatedAt
	}
}
