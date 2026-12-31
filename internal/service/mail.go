package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/rendratry/heycloud-backend/internal/crypto"
	"github.com/rendratry/heycloud-backend/internal/domain"
	"github.com/rendratry/heycloud-backend/internal/mail"
	"github.com/rendratry/heycloud-backend/internal/repository"
)

const (
	// emailValidity is how long delivery is tried by default.
	emailValidity = 3 * 24 * time.Hour
	maxEmailRetry = time.Hour
	maxSubject    = 200
)

// Mail queues emails in the database and delivers them in the background, so
// that a mail server that is down neither blocks nor loses anything. A nil
// *Mail, or one without a Sender, drops emails.
type Mail struct {
	Store  *repository.Store
	Cipher *crypto.Cipher
	Sender mail.Sender
	WebURL string
}

// Email is one message to one person.
type Email struct {
	To string
	// Key names the event, such as "invoice-reminder:42:7d". An email with a key
	// that was used before is dropped, so callers can safely repeat themselves.
	// Empty always sends.
	Key string
	// ValidFor ends delivery attempts. 0 means three days.
	ValidFor time.Duration
	mail.Message
}

func (m *Mail) Enabled() bool { return m != nil && m.Sender != nil }

// Link returns the address of a page on the website.
func (m *Mail) Link(path string) string {
	if m == nil {
		return path
	}
	return m.WebURL + path
}

// Queue stores the email for delivery. Pass the transaction of the change that
// the email is about: then it is sent if, and only if, the change is saved.
func (m *Mail) Queue(ctx context.Context, tx *repository.Store, e Email) error {
	if !m.Enabled() || strings.HasSuffix(e.To, "@"+domain.NoMailDomain) {
		return nil
	}
	if e.ValidFor == 0 {
		e.ValidFor = emailValidity
	}
	if s := []rune(e.Subject); len(s) > maxSubject {
		e.Subject = string(s[:maxSubject-1]) + "…"
	}
	raw, err := json.Marshal(e.Message)
	if err != nil {
		return err
	}
	content, err := m.Cipher.Encrypt(string(raw))
	if err != nil {
		return err
	}
	row := domain.Email{Recipient: e.To, Subject: e.Subject, EncryptedContent: &content, ExpiresAt: time.Now().Add(e.ValidFor).UnixMilli()}
	if e.Key != "" {
		row.DedupeKey = &e.Key
	}
	return tx.QueueEmail(ctx, &row)
}

// Run delivers queued emails until ctx is cancelled.
func (m *Mail) Run(ctx context.Context) {
	if m.Enabled() {
		every(ctx, 3*time.Second, m.Deliver)
	}
}

// Deliver tries every email that is due once.
func (m *Mail) Deliver(ctx context.Context) error {
	due, err := m.Store.DueEmails(ctx, repository.Now())
	if err != nil {
		return err
	}
	for _, e := range due {
		if ctx.Err() != nil {
			return nil
		}
		if err := m.deliver(ctx, e); err != nil {
			return err
		}
	}
	return nil
}

func (m *Mail) deliver(ctx context.Context, e domain.Email) error {
	now := time.Now()
	if e.ExpiresAt <= now.UnixMilli() {
		slog.Error("email given up", "email", e.ID, "attempts", e.Attempts, "error", e.LastError)
		return m.Store.GiveUpEmail(ctx, e.ID)
	}
	claimed, err := m.Store.ClaimEmail(ctx, e, now.Add(emailRetry(e.Attempts+1)).UnixMilli())
	if err != nil || !claimed {
		return err
	}
	err = m.send(ctx, e)
	if err == nil {
		return m.Store.MarkEmailSent(ctx, e.ID)
	}
	slog.Error("email not sent", "email", e.ID, "attempt", e.Attempts+1, "error", err)
	if saveErr := m.Store.NoteEmailError(ctx, e.ID, err.Error()); saveErr != nil {
		return saveErr
	}
	if errors.Is(err, mail.ErrRejected) {
		return m.Store.GiveUpEmail(ctx, e.ID)
	}
	return nil
}

func (m *Mail) send(ctx context.Context, e domain.Email) error {
	if e.EncryptedContent == nil {
		return errors.New("the email has no content")
	}
	raw, err := m.Cipher.Decrypt(*e.EncryptedContent)
	if err != nil {
		return err
	}
	var message mail.Message
	if err := json.Unmarshal([]byte(raw), &message); err != nil {
		return err
	}
	return m.Sender.Send(ctx, fmt.Sprintf("%d.%d", e.ID, e.CreatedAt), e.Recipient, message)
}

// emailRetry waits 1, 4, 9... minutes, and at most an hour.
func emailRetry(attempt int) time.Duration {
	return min(time.Duration(attempt*attempt)*time.Minute, maxEmailRetry)
}
