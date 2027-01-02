package orchestrator

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"slices"
	"time"

	"github.com/rendratry/heycloud-backend/internal/domain"
)

// PublicAccess opens a database to the internet, through a gate that checks
// the address of every visitor.
type PublicAccess struct {
	Port int
	// Open lets every address in. Otherwise only Networks may connect.
	Open     bool
	Networks []string
	// Certificate and Key encrypt the connections.
	Certificate, Key string
}

// tlsYears is longer than any database will run, because clients pin the CA.
const tlsYears = 30

// NewDatabaseTLS makes a certificate for one host, signed by a CA that exists
// only for it. The key of the CA is thrown away, so it can never sign another.
func NewDatabaseTLS(host string) (ca, certificate, key string, err error) {
	from := time.Now().Add(-time.Hour)
	until := from.AddDate(tlsYears, 0, 0)
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return "", "", "", err
	}
	root := &x509.Certificate{SerialNumber: serial(), Subject: pkix.Name{Organization: []string{"Hey Cloud"}, CommonName: "Hey Cloud " + host + " CA"},
		NotBefore: from, NotAfter: until, IsCA: true, BasicConstraintsValid: true, MaxPathLenZero: true, KeyUsage: x509.KeyUsageCertSign}
	rootDER, err := x509.CreateCertificate(rand.Reader, root, root, &caKey.PublicKey, caKey)
	if err != nil {
		return "", "", "", err
	}
	if root, err = x509.ParseCertificate(rootDER); err != nil {
		return "", "", "", err
	}
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return "", "", "", err
	}
	// The common name is limited to 64 characters; clients read the DNS name.
	leaf := &x509.Certificate{SerialNumber: serial(), Subject: pkix.Name{CommonName: "Hey Cloud Database"}, DNSNames: []string{host},
		NotBefore: from, NotAfter: until, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	leafDER, err := x509.CreateCertificate(rand.Reader, leaf, root, &leafKey.PublicKey, caKey)
	if err != nil {
		return "", "", "", err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(leafKey)
	if err != nil {
		return "", "", "", err
	}
	encode := func(kind string, der []byte) string {
		return string(pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der}))
	}
	return encode("CERTIFICATE", rootDER), encode("CERTIFICATE", leafDER), encode("PRIVATE KEY", keyDER), nil
}

func serial() *big.Int {
	n, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	return n.Add(n, big.NewInt(1))
}

// tlsUsers are the system users of the servers that encrypt by themselves. The
// gate does it for Valkey.
var tlsUsers = map[string]string{domain.EngineMySQL: "mysql", domain.EngineMariaDB: "mysql", domain.EnginePostgreSQL: "postgres"}

func renderGate(s Site) (string, error) { return renderGateTo(s, "") }

// renderGateTo makes a gate that forwards to the one on another server, as
// "address:port". It still refuses the addresses that the client does not allow.
func renderGateTo(s Site, relayTo string) (string, error) {
	d := s.Database
	login := domain.NewDatabaseLogin(d.Engine, d.Password)
	networks := d.Public.Networks
	if s.RelayFrom != "" {
		networks = append(slices.Clone(networks), s.RelayFrom)
	}
	return renderConfig("gate.conf.tmpl", map[string]any{"Open": d.Public.Open, "Networks": networks, "RelayTo": relayTo,
		"Host": login.Host, "Port": login.Port, "TerminateTLS": relayTo == "" && tlsUsers[d.Engine] == ""})
}

// provisionDatabase installs a database without a backend. The data was
// already moved or restored when it had to be.
func (c *connection) provisionDatabase(ctx context.Context, s Site, log LogFunc) error {
	log("info", "Menjalankan database", true)
	return c.script(ctx, output(log), "db-provision", id(s), s.subnet())
}

func (e SSHExecutor) ApplyAccess(ctx context.Context, t Target, s Site, log LogFunc) error {
	gate, err := renderGate(s)
	if err != nil {
		return err
	}
	return withNode(ctx, t, func(c *connection) error {
		if err := c.upload(ctx, siteDir(s)+"/gate/nginx.conf", gate); err != nil {
			return err
		}
		return c.script(ctx, output(log), "db-access", id(s))
	})
}
