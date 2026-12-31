package orchestrator

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/rendratry/heycloud-backend/deploy/templates"
)

// ErrHostKeyMismatch means the server is not the one that was first registered.
var ErrHostKeyMismatch = errors.New("SSH host key does not match the pinned key")

const nodeRoot = "/opt/heycloud"

// SSHExecutor runs deploy/templates/node.sh on the node over SSH.
type SSHExecutor struct {
	ACMEEmail string
}

// ValidateCredential catches unusable keys before they are stored.
func ValidateCredential(authType, credential string) error {
	_, err := authMethods(authType, credential)
	return err
}

func authMethods(authType, credential string) ([]ssh.AuthMethod, error) {
	if authType == "ssh_key" {
		signer, err := ssh.ParsePrivateKey([]byte(credential))
		if err != nil {
			var locked *ssh.PassphraseMissingError
			if errors.As(err, &locked) {
				return nil, errors.New("the private key is protected by a passphrase, which is not supported")
			}
			return nil, errors.New("the private key is not a valid OpenSSH or PEM key")
		}
		return []ssh.AuthMethod{ssh.PublicKeys(signer)}, nil
	}
	return []ssh.AuthMethod{
		ssh.Password(credential),
		ssh.KeyboardInteractive(func(_, _ string, questions []string, _ []bool) ([]string, error) {
			answers := make([]string, len(questions))
			for i := range answers {
				answers[i] = credential
			}
			return answers, nil
		}),
	}, nil
}

func hostKeyCheck(t Target) (ssh.HostKeyCallback, []string, error) {
	if t.HostKey == "" {
		return func(_ string, _ net.Addr, key ssh.PublicKey) error {
			return t.PinHostKey(strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key))))
		}, nil, nil
	}
	pinned, _, _, _, err := ssh.ParseAuthorizedKey([]byte(t.HostKey))
	if err != nil {
		return nil, nil, fmt.Errorf("stored host key is unreadable: %w", err)
	}
	// Ask only for the pinned key type, since servers usually hold several.
	algorithms := []string{pinned.Type()}
	if pinned.Type() == ssh.KeyAlgoRSA {
		algorithms = []string{ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256}
	}
	check := ssh.FixedHostKey(pinned)
	return func(host string, addr net.Addr, key ssh.PublicKey) error {
		if check(host, addr, key) != nil {
			return ErrHostKeyMismatch
		}
		return nil
	}, algorithms, nil
}

type connection struct {
	client *ssh.Client
	stop   func() bool
}

func (c *connection) Close() {
	c.stop()
	c.client.Close()
}

func dial(ctx context.Context, t Target) (*connection, error) {
	auth, err := authMethods(t.AuthType, t.Credential)
	if err != nil {
		return nil, err
	}
	callback, algorithms, err := hostKeyCheck(t)
	if err != nil {
		return nil, err
	}
	addr := net.JoinHostPort(t.IP, strconv.Itoa(t.Port))
	raw, err := (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("connect: %w", err)
	}
	raw.SetDeadline(time.Now().Add(20 * time.Second)) //nolint:errcheck
	conn, chans, reqs, err := ssh.NewClientConn(raw, addr, &ssh.ClientConfig{
		User: t.User, Auth: auth, HostKeyCallback: callback, HostKeyAlgorithms: algorithms,
	})
	if err != nil {
		raw.Close()
		if errors.Is(err, ErrHostKeyMismatch) {
			return nil, ErrHostKeyMismatch
		}
		return nil, fmt.Errorf("SSH handshake: %w", err)
	}
	raw.SetDeadline(time.Time{}) //nolint:errcheck
	client := ssh.NewClient(conn, chans, reqs)
	// Closing the connection is the only way to interrupt a running command.
	return &connection{client: client, stop: context.AfterFunc(ctx, func() { client.Close() })}, nil
}

// run executes command, feeds it stdin and passes every output line to onLine.
func (c *connection) run(ctx context.Context, command, stdin string, onLine func(string)) error {
	session, err := c.client.NewSession()
	if err != nil {
		return err
	}
	defer session.Close()
	session.Stdin = strings.NewReader(stdin)
	reader, writer := io.Pipe()
	session.Stdout, session.Stderr = writer, writer

	var wg sync.WaitGroup
	wg.Go(func() {
		lines := bufio.NewReaderSize(reader, 4096)
		for {
			// Overlong lines arrive in pieces instead of blocking the pipe.
			line, _, err := lines.ReadLine()
			if err != nil {
				return
			}
			if s := strings.TrimSpace(strings.ToValidUTF8(string(line), "")); s != "" {
				onLine(s)
			}
		}
	})
	err = session.Run(command)
	writer.Close()
	wg.Wait()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func (c *connection) script(ctx context.Context, onLine func(string), args ...string) error {
	body, err := templates.FS.ReadFile("node.sh")
	if err != nil {
		return err
	}
	command := "sh -s --"
	for _, a := range args {
		command += " " + shellQuote(a)
	}
	return c.run(ctx, command, string(body), onLine)
}

func (c *connection) upload(ctx context.Context, path, content string) error {
	dir := path[:strings.LastIndex(path, "/")]
	var output []string
	err := c.run(ctx, fmt.Sprintf("mkdir -p %s && cat > %s", shellQuote(dir), shellQuote(path)), content,
		func(l string) { output = append(output, l) })
	if err != nil {
		return fmt.Errorf("upload %s: %w: %s", path, err, strings.Join(output, "; "))
	}
	return nil
}

func (e SSHExecutor) Probe(ctx context.Context, t Target) (NodeSpecs, error) {
	c, err := dial(ctx, t)
	if err != nil {
		return NodeSpecs{}, err
	}
	defer c.Close()
	values := map[string]string{}
	err = c.script(ctx, func(line string) {
		if k, v, ok := strings.Cut(line, "="); ok {
			values[k] = v
		}
	}, "probe")
	if err != nil {
		return NodeSpecs{}, fmt.Errorf("probe: %w", err)
	}
	number := func(k string) int { n, _ := strconv.Atoi(values[k]); return n }
	return NodeSpecs{
		CPUCores: number("cpu"), RAMTotalMB: number("ram_total"), RAMUsedMB: number("ram_used"),
		DiskTotalGB: number("disk_total"), DiskUsedGB: number("disk_used"),
		DockerVersion: values["docker"], DockerAvailable: values["docker"] != "", CaddyAvailable: values["caddy"] == "1",
	}, nil
}

func (e SSHExecutor) Provision(ctx context.Context, t Target, s Site, log LogFunc) error {
	compose, err := renderCompose(s)
	if err != nil {
		return err
	}
	page, err := renderPage(s)
	if err != nil {
		return err
	}
	caddyfile, err := renderConfig("Caddyfile.tmpl", map[string]any{"Email": e.ACMEEmail})
	if err != nil {
		return err
	}
	log("info", "Menghubungkan ke server", true)
	c, err := dial(ctx, t)
	if err != nil {
		return err
	}
	defer c.Close()

	log("info", "Menyiapkan berkas website", true)
	dir := siteDir(s)
	files := [][2]string{{nodeRoot + "/caddy/Caddyfile", caddyfile}, {dir + "/compose.yml", compose}}
	if page != "" {
		files = append(files, [2]string{dir + "/public/index.html", page})
	}
	for _, f := range files {
		if err := c.upload(ctx, f[0], f[1]); err != nil {
			return err
		}
	}
	if err := c.uploadCaddy(ctx, s, false); err != nil {
		return err
	}
	repo := ""
	if s.Template == "static_site" {
		repo = s.RepoOrImage
	}
	log("info", "Menjalankan website", true)
	return c.script(ctx, output(log), "provision", id(s), s.subnet(), strconv.Itoa(s.port()), repo)
}

func (e SSHExecutor) Restart(ctx context.Context, t Target, s Site, log LogFunc) error {
	return withNode(ctx, t, func(c *connection) error {
		return c.script(ctx, output(log), "restart", id(s), strconv.Itoa(s.port()))
	})
}

func (e SSHExecutor) Suspend(ctx context.Context, t Target, s Site, log LogFunc) error {
	return withNode(ctx, t, func(c *connection) error {
		if err := c.uploadCaddy(ctx, s, true); err != nil {
			return err
		}
		return c.script(ctx, output(log), "suspend", id(s))
	})
}

func (e SSHExecutor) Unsuspend(ctx context.Context, t Target, s Site, log LogFunc) error {
	return withNode(ctx, t, func(c *connection) error {
		if err := c.uploadCaddy(ctx, s, false); err != nil {
			return err
		}
		return c.script(ctx, output(log), "unsuspend", id(s), strconv.Itoa(s.port()))
	})
}

func (e SSHExecutor) Teardown(ctx context.Context, t Target, s Site, log LogFunc) error {
	return withNode(ctx, t, func(c *connection) error {
		return c.script(ctx, output(log), "teardown", id(s))
	})
}

func (SSHExecutor) CheckSSL(ctx context.Context, ip, host string) error {
	return checkTLS(ctx, net.JoinHostPort(ip, "443"), host)
}

func (c *connection) uploadCaddy(ctx context.Context, s Site, suspended bool) error {
	conf, err := renderSiteCaddy(s, suspended)
	if err != nil {
		return err
	}
	return c.upload(ctx, nodeRoot+"/caddy/sites/"+id(s)+".caddy.new", conf)
}

func withNode(ctx context.Context, t Target, fn func(*connection) error) error {
	c, err := dial(ctx, t)
	if err != nil {
		return err
	}
	defer c.Close()
	return fn(c)
}

func id(s Site) string      { return strconv.FormatInt(s.DeploymentID, 10) }
func siteDir(s Site) string { return nodeRoot + "/sites/" + id(s) }

func output(log LogFunc) func(string) {
	return func(line string) { log("info", line, false) }
}
