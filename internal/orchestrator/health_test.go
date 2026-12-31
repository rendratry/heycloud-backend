package orchestrator

import (
	"crypto/x509"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

func TestNetChecker(t *testing.T) {
	methods := ""
	srv := httptest.NewTLSServer(nil)
	defer srv.Close()
	ip, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	number, _ := strconv.Atoi(port)
	roots := x509.NewCertPool()
	roots.AddCert(srv.Certificate())
	c := NetChecker{HTTPSPort: number, Roots: roots}
	ctx := t.Context()

	answer := func(byMethod map[string]int) {
		srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			methods += r.Method + " "
			w.Header().Set("Location", "/elsewhere")
			w.WriteHeader(byMethod[r.Method])
		})
	}
	for _, tt := range []struct {
		name      string
		head, get int
		methods   string
		want      string
	}{
		{"up", 200, 200, "HEAD ", ""},
		{"a redirect is not followed", 302, 500, "HEAD ", ""},
		{"an API without a home page", 404, 404, "HEAD ", ""},
		{"HEAD is not supported", 500, 200, "HEAD GET ", ""},
		{"container stopped", 502, 502, "HEAD GET ", "error 502, kemungkinan"},
		{"application error", 500, 500, "HEAD GET ", "error 500"},
	} {
		methods = ""
		answer(map[string]int{"HEAD": tt.head, "GET": tt.get})
		err := c.Site(ctx, ip, "example.com")
		if got := errorText(err); (tt.want == "") != (err == nil) || !strings.Contains(got, tt.want) || methods != tt.methods {
			t.Errorf("%s: got %q after %q", tt.name, got, methods)
		}
	}
	if got := errorText(c.Site(ctx, ip, "toko.example.org")); !strings.Contains(got, "Sertifikat SSL") {
		t.Errorf("wrong name: got %q", got)
	}
	if got := errorText(NetChecker{HTTPSPort: number}.Site(ctx, ip, "example.com")); !strings.Contains(got, "Sertifikat SSL") {
		t.Errorf("untrusted: got %q", got)
	}

	// One open port is enough, whichever it is.
	closed := closedPort(t)
	if err := c.Node(ctx, ip, closed); err != nil {
		t.Errorf("only HTTPS is open: %v", err)
	}
	if err := (NetChecker{HTTPSPort: closed}).Node(ctx, ip, number); err != nil {
		t.Errorf("only SSH is open: %v", err)
	}
	if err := (NetChecker{HTTPSPort: closed}).Node(ctx, ip, closed); err == nil {
		t.Error("a server without open ports is down")
	}
	if got := errorText(NetChecker{HTTPSPort: closed}.Site(ctx, ip, "example.com")); !strings.Contains(got, "Koneksi") {
		t.Errorf("refused: got %q", got)
	}
}

func errorText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func closedPort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}
