package orchestrator

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"time"
)

// HealthChecker looks at servers and websites from outside, like a visitor.
// Its errors are shown to staff, in Indonesian.
type HealthChecker interface {
	// Online tells whether this machine has internet access itself. Without it
	// every check fails and says nothing.
	Online(ctx context.Context) bool
	Node(ctx context.Context, ip string, sshPort int) error
	Site(ctx context.Context, ip, host string) error
	// Port checks a service that is not a website, such as a database.
	Port(ctx context.Context, ip string, port int) error
}

const (
	connectTimeout = 5 * time.Second
	answerTimeout  = 10 * time.Second
)

// NetChecker checks over the real network.
type NetChecker struct {
	// HTTPSPort and Roots are only set by tests.
	HTTPSPort int
	Roots     *x509.CertPool
}

func (c NetChecker) httpsPort() int {
	if c.HTTPSPort != 0 {
		return c.HTTPSPort
	}
	return 443
}

// anyAnswers reports whether at least one address accepts a connection.
func anyAnswers(ctx context.Context, addrs ...string) bool {
	ctx, cancel := context.WithTimeout(ctx, connectTimeout)
	defer cancel()
	results := make(chan error, len(addrs))
	for _, addr := range addrs {
		go func() {
			conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", addr)
			if err == nil {
				conn.Close()
			}
			results <- err
		}()
	}
	for range addrs {
		if <-results == nil {
			return true
		}
	}
	return false
}

func (NetChecker) Online(ctx context.Context) bool {
	return anyAnswers(ctx, "1.1.1.1:443", "8.8.8.8:443")
}

// Node needs one open port. A server whose SSH is blocked still serves sites.
func (c NetChecker) Node(ctx context.Context, ip string, sshPort int) error {
	ssh, web := strconv.Itoa(sshPort), strconv.Itoa(c.httpsPort())
	if anyAnswers(ctx, net.JoinHostPort(ip, ssh), net.JoinHostPort(ip, web)) {
		return nil
	}
	return fmt.Errorf("Tidak ada jawaban di port %s maupun %s", ssh, web)
}

func (NetChecker) Port(ctx context.Context, ip string, port int) error {
	if anyAnswers(ctx, net.JoinHostPort(ip, strconv.Itoa(port))) {
		return nil
	}
	return fmt.Errorf("Tidak ada jawaban di port %d", port)
}

// Site asks the node itself, so a wrong DNS record is not noticed here.
func (c NetChecker) Site(ctx context.Context, ip, host string) error {
	ctx, cancel := context.WithTimeout(ctx, answerTimeout)
	defer cancel()
	// Monitoring leaves HEAD out of the traffic of a site. Not every
	// application supports it, so an error only counts when GET fails as well.
	status, err := c.request(ctx, http.MethodHead, ip, host)
	if err == nil && status >= 500 {
		status, err = c.request(ctx, http.MethodGet, ip, host)
	}
	switch {
	case err != nil:
		return explainFailure(err)
	case status == http.StatusBadGateway || status == http.StatusServiceUnavailable || status == http.StatusGatewayTimeout:
		return fmt.Errorf("Menjawab error %d, kemungkinan aplikasinya berhenti", status)
	case status >= 500:
		return fmt.Errorf("Menjawab error %d", status)
	}
	return nil
}

func (c NetChecker) request(ctx context.Context, method, ip, host string) (int, error) {
	client := http.Client{
		Transport: &http.Transport{
			DisableKeepAlives: true,
			TLSClientConfig:   &tls.Config{RootCAs: c.Roots, MinVersion: tls.VersionTLS12},
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{Timeout: connectTimeout}).DialContext(ctx, "tcp", net.JoinHostPort(ip, strconv.Itoa(c.httpsPort())))
			},
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	req, err := http.NewRequestWithContext(ctx, method, "https://"+host+"/", nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("User-Agent", "HeyCloud-Monitor")
	res, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	res.Body.Close()
	return res.StatusCode, nil
}

func explainFailure(err error) error {
	var invalid *tls.CertificateVerificationError
	var alert tls.AlertError
	var timeout net.Error
	switch {
	case errors.As(err, &invalid), errors.As(err, &alert):
		return errors.New("Sertifikat SSL tidak berlaku atau tidak ada")
	case errors.As(err, &timeout) && timeout.Timeout(), errors.Is(err, context.DeadlineExceeded):
		return errors.New("Tidak menjawab dalam 10 detik")
	default:
		return errors.New("Koneksi ke website gagal")
	}
}

// AlwaysUp is used while nodes are simulated: they have made-up addresses.
type AlwaysUp struct{}

func (AlwaysUp) Online(context.Context) bool                { return true }
func (AlwaysUp) Node(context.Context, string, int) error    { return nil }
func (AlwaysUp) Port(context.Context, string, int) error    { return nil }
func (AlwaysUp) Site(context.Context, string, string) error { return nil }
