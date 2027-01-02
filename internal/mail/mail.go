// Package mail turns messages into emails and sends them over SMTP.
package mail

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"regexp"
	"strings"
	"time"

	gomail "github.com/wneessen/go-mail"

	"github.com/rendratry/heycloud-backend/internal/format"
)

// Message is the content of one email. The layout is the same for all of them,
// so that callers only write text. Everything is escaped.
type Message struct {
	// Language is that of the texts below. The fixed parts of the layout follow it.
	Language format.Language `json:"language,omitempty"`
	Subject  string          `json:"subject"`
	// Heading is the title inside the email. Empty repeats the subject.
	Heading string `json:"heading,omitempty"`
	// Greeting is the reader's name. Empty leaves the greeting out.
	Greeting string   `json:"greeting,omitempty"`
	Lines    []string `json:"lines"` // one paragraph each
	Facts    []Fact   `json:"facts,omitempty"`
	// Quote is text someone else wrote, with its line breaks.
	Quote  string  `json:"quote,omitempty"`
	Button *Button `json:"button,omitempty"`
	// Notes are small print below the button.
	Notes []string `json:"notes,omitempty"`
}

// Fact is one row of a summary, such as an invoice number.
type Fact struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

type Button struct {
	Label string `json:"label"`
	URL   string `json:"url"`
}

var (
	//go:embed message.html
	page   string
	layout = template.Must(template.New("message").Parse(page))
	// logo travels with each email, so that it shows without loading remote images.
	// Its background is opaque: mail apps with a dark theme would hide the dark letters.
	//go:embed logo.png
	logo []byte
)

func (m Message) normalized() Message {
	m.Subject = strings.Join(strings.Fields(m.Subject), " ")
	if m.Heading == "" {
		m.Heading = m.Subject
	}
	m.Greeting = safeName(m.Greeting)
	return m
}

// Hello, ButtonHelp and Footer are the fixed parts of the layout.
func (m Message) Hello() string { return m.Language.Pick("Halo", "Hello") }

func (m Message) ButtonHelp() string {
	return m.Language.Pick("Tombol tidak bisa dibuka? Salin alamat ini ke browser:", "Button not working? Copy this address into your browser:")
}

func (m Message) Footer() string {
	return m.Language.Pick("Email otomatis dari Hey Cloud.", "Automatic email from Hey Cloud.")
}

var linkLike = regexp.MustCompile(`[/:@]|\.\S`)

// safeName drops names that may hold a link. Anyone can register someone else's
// address, and our emails must not carry their advertisement.
func safeName(name string) string {
	if linkLike.MatchString(name) {
		return ""
	}
	return strings.Join(strings.Fields(name), " ")
}

func (m Message) html() (string, error) {
	var out bytes.Buffer
	err := layout.Execute(&out, m.normalized())
	return out.String(), err
}

func (m Message) text() string {
	m = m.normalized()
	var parts []string
	if m.Greeting != "" {
		parts = append(parts, m.Hello()+" "+m.Greeting+",")
	}
	parts = append(parts, m.Lines...)
	if len(m.Facts) > 0 {
		rows := make([]string, len(m.Facts))
		for i, f := range m.Facts {
			rows[i] = f.Label + ": " + f.Value
		}
		parts = append(parts, strings.Join(rows, "\n"))
	}
	if m.Quote != "" {
		parts = append(parts, "> "+strings.ReplaceAll(m.Quote, "\n", "\n> "))
	}
	if m.Button != nil {
		parts = append(parts, m.Button.Label+":\n"+m.Button.URL)
	}
	parts = append(parts, m.Notes...)
	return strings.Join(append(parts, "Hey Cloud"), "\n\n") + "\n"
}

// Sender delivers one email. The id stays the same when it is tried again.
type Sender interface {
	Send(ctx context.Context, id, to string, m Message) error
}

// ErrRejected means the server refuses this recipient for good.
var ErrRejected = errors.New("recipient rejected")

// SMTP sends through any mail service that offers SMTP.
type SMTP struct {
	Host               string
	Port               int
	Username, Password string
	From, ReplyTo      string // "Name <address>" or an address
	// AllowPlaintext is for a mail catcher on the developer's machine.
	AllowPlaintext bool
}

func (s SMTP) Send(ctx context.Context, id, to string, m Message) error {
	msg, err := s.compose(id, to, m)
	if err != nil {
		return err
	}
	options := []gomail.Option{gomail.WithPort(s.Port), gomail.WithTimeout(20 * time.Second)}
	switch {
	case s.Port == 465:
		options = append(options, gomail.WithSSL())
	case s.AllowPlaintext:
		options = append(options, gomail.WithTLSPolicy(gomail.TLSOpportunistic))
	default:
		options = append(options, gomail.WithTLSPolicy(gomail.TLSMandatory))
	}
	if s.Username != "" {
		options = append(options, gomail.WithSMTPAuth(gomail.SMTPAuthAutoDiscover), gomail.WithUsername(s.Username), gomail.WithPassword(s.Password))
	}
	client, err := gomail.NewClient(s.Host, options...)
	if err != nil {
		return err
	}
	err = client.DialAndSendWithContext(ctx, msg)
	var failed *gomail.SendError
	if errors.As(err, &failed) && failed.Reason == gomail.ErrSMTPRcptTo && failed.ErrorCode() >= 500 {
		return fmt.Errorf("%w: %w", ErrRejected, err)
	}
	return err
}

func (s SMTP) compose(id, to string, m Message) (*gomail.Msg, error) {
	html, err := m.html()
	if err != nil {
		return nil, err
	}
	msg := gomail.NewMsg()
	if err := msg.From(s.From); err != nil {
		return nil, err
	}
	if s.ReplyTo != "" {
		if err := msg.ReplyTo(s.ReplyTo); err != nil {
			return nil, err
		}
	}
	if err := msg.To(to); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrRejected, err)
	}
	sender := msg.GetFrom()[0].Address
	msg.SetMessageIDWithValue(id + sender[strings.LastIndex(sender, "@"):])
	msg.SetGenHeader("Auto-Submitted", "auto-generated")
	msg.SetDate()
	msg.Subject(m.normalized().Subject)
	msg.SetBodyString(gomail.TypeTextPlain, m.text())
	msg.AddAlternativeString(gomail.TypeTextHTML, html)
	// The layout refers to it as cid:logo.png.
	return msg, msg.EmbedReader("logo.png", bytes.NewReader(logo))
}

// Log prints emails instead of sending them. Only for development: the output
// contains working password reset links.
type Log struct{}

func (Log) Send(_ context.Context, id, to string, m Message) error {
	slog.Info("email not sent, SMTP_HOST is empty", "id", id, "to", to, "subject", m.Subject, "text", m.text())
	return nil
}
