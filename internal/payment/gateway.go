// Package payment abstracts the payment gateway.
package payment

import (
	"context"
	"crypto/rand"
	"errors"
	"net/url"
	"strconv"
	"sync"
)

type CheckoutRequest struct {
	InvoiceNumber string
	Description   string
	AmountIDR     int64
	ExpiresHours  int
	BuyerName     string
	BuyerEmail    string
	BuyerPhone    string
	ReturnURL     string
	CancelURL     string
}

type Session struct {
	Reference string
	URL       string
}

type State string

const (
	StatePending State = "pending"
	StatePaid    State = "paid"
	StateClosed  State = "closed"
)

// Transaction is what the gateway itself reports, never what a webhook claims.
type Transaction struct {
	ID            string
	InvoiceNumber string
	AmountIDR     int64
	State         State
}

// ErrUnknownTransaction means the gateway answered and does not know the id.
var ErrUnknownTransaction = errors.New("payment: unknown transaction")

type PaymentGateway interface {
	Name() string
	CreateCheckout(ctx context.Context, req CheckoutRequest) (Session, error)
	// Transaction looks a transaction up at the gateway.
	Transaction(ctx context.Context, id string) (Transaction, error)
}

// Manual takes the place of a gateway while there is none. Staff confirms the
// payments, so nothing that arrives from outside can.
type Manual struct{}

func (Manual) Name() string { return "manual" }

func (Manual) CreateCheckout(context.Context, CheckoutRequest) (Session, error) {
	return Session{}, errors.New("payment: no gateway is configured")
}

func (Manual) Transaction(context.Context, string) (Transaction, error) {
	return Transaction{}, ErrUnknownTransaction
}

// MockGateway stands in for iPaymu during development. It only recognizes
// transactions it issued through Pay, so a forged webhook still fails.
type MockGateway struct {
	WebURL string
	mu     sync.Mutex
	paid   map[string]Transaction
}

func (*MockGateway) Name() string { return "mock" }

func (m *MockGateway) CreateCheckout(_ context.Context, req CheckoutRequest) (Session, error) {
	q := url.Values{"mock_payment": {"1"}, "invoice": {req.InvoiceNumber}, "amount": {strconv.FormatInt(req.AmountIDR, 10)}}
	return Session{Reference: "mock-" + rand.Text(), URL: m.WebURL + "/dashboard/billing?" + q.Encode()}, nil
}

// Pay simulates the buyer completing the payment and returns the transaction id.
func (m *MockGateway) Pay(invoiceNumber string, amount int64) string {
	id := "mock-trx-" + rand.Text()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.paid == nil {
		m.paid = map[string]Transaction{}
	}
	m.paid[id] = Transaction{ID: id, InvoiceNumber: invoiceNumber, AmountIDR: amount, State: StatePaid}
	return id
}

func (m *MockGateway) Transaction(_ context.Context, id string) (Transaction, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if t, ok := m.paid[id]; ok {
		return t, nil
	}
	return Transaction{}, ErrUnknownTransaction
}
