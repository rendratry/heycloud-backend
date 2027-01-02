package mail

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

func TestCompose(t *testing.T) {
	m := Message{Subject: "Balasan\r\nBcc: x@example.com", Greeting: "Budi", Lines: []string{"Satu <b>", "Dua"},
		Facts: []Fact{{"Total", "Rp 49.000"}}, Quote: "a\n<script>", Button: &Button{"Buka", "https://heycloud.id/reset-password#token=a.b"}, Notes: []string{"Catatan"}}
	s := SMTP{From: "Hey Cloud <no-reply@heycloud.id>", ReplyTo: "bantuan@heycloud.id"}
	msg, err := s.compose("7.1", "budi@example.com", m)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if _, err := msg.WriteTo(&out); err != nil {
		t.Fatal(err)
	}
	raw := out.String()
	for _, want := range []string{"Message-ID: <7.1@heycloud.id>", "Reply-To: <bantuan@heycloud.id>", "multipart/alternative", "Content-Id: <logo.png>", "Auto-Submitted: auto-generated"} {
		if !strings.Contains(raw, want) {
			t.Errorf("no %q in\n%s", want, raw)
		}
	}
	if strings.Contains(raw, "\nBcc:") {
		t.Error("a subject must not add headers")
	}
	html, err := m.html()
	if err != nil || strings.Contains(html, "<script>") || strings.Contains(html, "<b>") || !strings.Contains(html, `src="cid:logo.png"`) || !strings.Contains(html, `href="https://heycloud.id/reset-password#token=a.b"`) {
		t.Errorf("%v\n%s", err, html)
	}
	if text := m.text(); !strings.Contains(text, "Halo Budi,\n\nSatu <b>") || !strings.Contains(text, "> a\n> <script>") {
		t.Error(text)
	}
	m.Language = "en"
	if english, _ := m.html(); !strings.Contains(english, `lang="en"`) || !strings.Contains(english, "Hello Budi") || strings.Contains(english, "Halo") {
		t.Error(english)
	}
	if dir := os.Getenv("PREVIEW_DIR"); dir != "" {
		os.WriteFile(dir+"/mail.html", []byte(html), 0o600) //nolint:errcheck
	}
}

func TestSafeName(t *testing.T) {
	for name, want := range map[string]string{"Budi  Santoso": "Budi Santoso", "Moh. Budi": "Moh. Budi", "Hadiah di evil.example": "", "http://x": ""} {
		if got := safeName(name); got != want {
			t.Errorf("%q: got %q", name, got)
		}
	}
}
