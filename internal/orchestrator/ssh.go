package orchestrator

import (
	"archive/tar"
	"bufio"
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/rendratry/heycloud-backend/deploy/templates"
	"github.com/rendratry/heycloud-backend/internal/domain"
	"github.com/rendratry/heycloud-backend/internal/projectzip"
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

func scriptArgs(args []string) (out string) {
	for _, a := range args {
		out += " " + shellQuote(a)
	}
	return out
}

func (c *connection) script(ctx context.Context, onLine func(string), args ...string) error {
	body, err := templates.FS.ReadFile("node.sh")
	if err != nil {
		return err
	}
	return c.run(ctx, "sh -s --"+scriptArgs(args), string(body), onLine)
}

// pipe runs a node.sh command with stdin and stdout free for data.
func (c *connection) pipe(ctx context.Context, stdin io.Reader, stdout io.Writer, args ...string) error {
	body, err := templates.FS.ReadFile("node.sh")
	if err != nil {
		return err
	}
	session, err := c.client.NewSession()
	if err != nil {
		return err
	}
	defer session.Close()
	var stderr tail
	session.Stdin, session.Stdout, session.Stderr = stdin, stdout, &stderr
	err = session.Run("sh -c " + shellQuote(string(body)) + " node.sh" + scriptArgs(args))
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return fmt.Errorf("%s: %w: %s", args[0], err, strings.TrimSpace(string(stderr)))
	}
	return nil
}

// tail keeps the last part of what is written to it.
type tail []byte

func (t *tail) Write(p []byte) (int, error) {
	*t = append(*t, p...)
	if extra := len(*t) - 1500; extra > 0 {
		*t = append(tail(nil), (*t)[extra:]...)
	}
	return len(p), nil
}

// copyData streams the output of a node.sh command on one node into another
// command on the other node, through this process.
func copyData(ctx context.Context, from *connection, export []string, to *connection, load []string) error {
	reader, writer := io.Pipe()
	exported := make(chan error, 1)
	go func() {
		err := from.pipe(ctx, nil, writer, export...)
		writer.CloseWithError(err)
		exported <- err
	}()
	importErr := to.pipe(ctx, reader, io.Discard, load...)
	reader.CloseWithError(errors.New("the import stopped"))
	exportErr := <-exported
	return errors.Join(importErr, exportErr)
}

func (c *connection) upload(ctx context.Context, path, content string) error {
	dir := path[:strings.LastIndex(path, "/")]
	var output []string
	// These files hold passwords. Everything else is read by containers that
	// run as other users.
	mode := "644"
	if strings.HasSuffix(path, "/compose.yml") || strings.HasSuffix(path, "/compose.new.yml") || strings.HasSuffix(path, "/build.env") || strings.HasSuffix(path, "/git.env") || strings.HasSuffix(path, ".key") {
		mode = "600"
	}
	err := c.run(ctx, uploadCommand(dir, path, mode), content,
		func(l string) { output = append(output, l) })
	if err != nil {
		return fmt.Errorf("upload %s: %w: %s", path, err, strings.Join(output, "; "))
	}
	return nil
}

// uploadCommand writes stdin to path. $$ keeps parallel uploads of the shared
// Caddyfile apart. The folder can hold a client's repository, so a link in it
// must be replaced and never followed: "set -C" only creates new files, and
// "mv -T" does not move into a folder that a link leads to.
func uploadCommand(dir, path, mode string) string {
	return fmt.Sprintf("umask 022 && mkdir -p %[1]s && rm -f %[2]s.$$ && (umask 077 && set -C && cat > %[2]s.$$) && chmod %[3]s %[2]s.$$ && mv -fT %[2]s.$$ %[2]s",
		shellQuote(dir), shellQuote(path), mode)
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

func (e SSHExecutor) Provision(ctx context.Context, t Target, s Site, log LogFunc) (err error) {
	compose, err := renderCompose(s)
	if err != nil {
		return err
	}
	caddyfile, err := e.caddyfile()
	if err != nil {
		return err
	}
	log("info", "Menghubungkan ke server", true)
	c, err := dial(ctx, t)
	if err != nil {
		return err
	}
	defer c.Close()

	log("info", s.preparing(), true)
	dir := siteDir(s)
	files := [][2]string{{nodeRoot + "/caddy/Caddyfile", caddyfile}, {dir + "/compose.yml", compose}}
	var unused []string
	if s.isDatabase() {
		// No website, so nothing for Caddy.
		gate, err := renderGate(s)
		if err != nil {
			return err
		}
		start, err := templates.FS.ReadFile("db-start.sh")
		if err != nil {
			return err
		}
		files = [][2]string{{dir + "/compose.yml", compose}, {dir + "/gate/nginx.conf", gate}, {dir + "/tls/db-start.sh", string(start)},
			{dir + "/tls/server.crt", s.Database.Public.Certificate}, {dir + "/tls/server.key", s.Database.Public.Key}}
	}
	if s.Page != "" {
		// A running site shows the new page at once, so its photos come first
		// and those of the old page go last.
		if unused, err = c.uploadPhotos(ctx, s); err != nil {
			return err
		}
		files = append(files, [2]string{dir + "/public/index.html", s.Page})
	}
	for _, f := range files {
		if err := c.upload(ctx, f[0], f[1]); err != nil {
			return err
		}
	}
	if len(unused) > 0 {
		if err := c.pipe(ctx, nil, io.Discard, append([]string{"photos-drop", id(s)}, unused...)...); err != nil {
			return err
		}
	}
	if !s.isDatabase() {
		if err := c.uploadCaddy(ctx, s, false); err != nil {
			return err
		}
	}
	if from := cmp.Or(s.MoveDatabaseFrom, s.MoveFilesFrom); from != nil {
		old, dialErr := dial(ctx, *from)
		if dialErr != nil {
			return fmt.Errorf("reach the node that holds the data: %w", dialErr)
		}
		defer old.Close()
		if s.MoveDatabaseFrom != nil {
			log("info", "Memindahkan database", true)
			if err := c.script(ctx, output(log), "db-start", id(s), s.subnet()); err != nil {
				return err
			}
		}
		// The export stops the application, so bring it back if anything fails.
		defer func() {
			if err != nil {
				resumeOld(ctx, *from, s, log)
			}
		}()
		if s.MoveDatabaseFrom != nil {
			if err := copyData(ctx, old, []string{"db-export", id(s)}, c, []string{"db-import", id(s)}); err != nil {
				return fmt.Errorf("move the database: %w", err)
			}
		}
		if s.MoveFilesFrom != nil {
			log("info", "Memindahkan berkas aplikasi", true)
			if err := copyData(ctx, old, []string{"files-export", id(s)}, c, []string{"files-import", id(s), strconv.Itoa(s.Files.LimitMB)}); err != nil {
				return fmt.Errorf("move the files: %w", err)
			}
		}
	}
	if s.RestoreDatabase != nil {
		log("info", "Memulihkan database dari cadangan", true)
		if err := c.script(ctx, output(log), "db-start", id(s), s.subnet()); err != nil {
			return err
		}
		dump, err := s.RestoreDatabase(ctx)
		if err != nil {
			return err
		}
		defer dump.Close()
		if err := c.pipe(ctx, dump, io.Discard, "db-restore", id(s)); err != nil {
			return err
		}
	}
	if s.RestoreFiles != nil {
		log("info", "Memulihkan berkas dari cadangan", true)
		files, err := s.RestoreFiles(ctx)
		if err != nil {
			return err
		}
		defer files.Close()
		if err := c.pipe(ctx, files, io.Discard, "files-import", id(s), strconv.Itoa(s.Files.LimitMB)); err != nil {
			return err
		}
	}
	if s.isDatabase() {
		return c.provisionDatabase(ctx, s, log)
	}
	source, repo, err := c.prepareSource(ctx, s, log)
	if err != nil {
		return err
	}
	switch {
	case source == "build":
		log("info", s.building(), true)
	case s.isApp():
		log("info", "Menjalankan aplikasi", true)
	default:
		log("info", "Menjalankan website", true)
	}
	args := []string{"provision", id(s), s.subnet(), strconv.Itoa(s.port()), source, repo}
	if s.Files != nil {
		args = append(append(args, strconv.Itoa(s.Files.LimitMB)), s.Files.Folders...)
	}
	return s.explain(c.script(ctx, output(log), args...))
}

// uploadPhotos sends the photos that the node does not have yet, and returns
// those that the page no longer shows.
func (c *connection) uploadPhotos(ctx context.Context, s Site) (unused []string, err error) {
	var listed bytes.Buffer
	if err := c.pipe(ctx, nil, &listed, "photos", id(s)); err != nil {
		return nil, err
	}
	there := map[string]string{}
	for line := range strings.Lines(listed.String()) {
		name, size, _ := strings.Cut(strings.TrimSpace(line), " ")
		there[name] = size
	}
	var missing []Photo
	for _, p := range s.Photos {
		if there[p.Name] != strconv.FormatInt(p.Size, 10) {
			missing = append(missing, p)
		}
		delete(there, p.Name)
	}
	unused = slices.Sorted(maps.Keys(there))
	if len(missing) == 0 {
		return unused, nil
	}
	reader, writer := io.Pipe()
	go func() { writer.CloseWithError(tarPhotos(writer, missing)) }()
	err = c.pipe(ctx, reader, io.Discard, "photos-add", id(s))
	reader.CloseWithError(errors.New("the upload stopped"))
	return unused, err
}

func tarPhotos(w io.Writer, photos []Photo) error {
	archive := tar.NewWriter(w)
	for _, p := range photos {
		err := func() error {
			f, err := p.Open()
			if err != nil {
				return err
			}
			defer f.Close()
			if err := archive.WriteHeader(&tar.Header{Name: p.Name, Size: p.Size, Mode: 0o644}); err != nil {
				return err
			}
			_, err = io.Copy(archive, f)
			return err
		}()
		if err != nil {
			return fmt.Errorf("send photo %s: %w", p.Name, err)
		}
	}
	return archive.Close()
}

// prepareSource sends what the node cannot fetch by itself, and returns the
// source for node.sh. The repository is empty when the project is there already.
func (c *connection) prepareSource(ctx context.Context, s Site, log LogFunc) (source, repo string, err error) {
	source, repo = s.source()
	if s.GitToken != nil {
		token, err := s.GitToken(ctx)
		if err != nil {
			return source, repo, err
		}
		if err := c.upload(ctx, siteDir(s)+"/git.env", gitEnv(token)); err != nil {
			return source, repo, err
		}
	}
	switch {
	case s.Project != nil:
		err = c.pipe(ctx, s.Project, io.Discard, "unpack", id(s))
	case s.Template == domain.TemplateGitSite:
		log("info", "Mengunduh repositori Git", true)
		err = c.fetchFrontend(ctx, s, repo, log)
		repo = ""
	default:
		return source, repo, nil
	}
	if err == nil {
		err = c.upload(ctx, siteDir(s)+"/build.env", s.buildEnv())
	}
	return source, repo, err
}

// fetchFrontend clones a landing page. Unlike a backend it needs no Dockerfile.
func (c *connection) fetchFrontend(ctx context.Context, s Site, repo string, log LogFunc) error {
	if err := s.explain(c.script(ctx, output(log), "fetch", id(s), repo)); err != nil {
		return err
	}
	archive := limitedBuffer{max: maxMainFiles}
	if err := c.pipe(ctx, nil, &archive, "main-files", id(s)); err != nil {
		return err
	}
	files, err := untar(&archive.Buffer)
	if err != nil {
		return fmt.Errorf("read the repository: %w", err)
	}
	project, err := projectzip.DetectFrontend(files)
	switch {
	case err != nil:
		return &ClientError{"Cara membangun proyek ini tidak ditemukan. Tambahkan skrip build di package.json, atau sertakan Dockerfile."}
	case project.Kind == "":
		return &ClientError{"Tidak ada index.html, package.json, atau Dockerfile di folder utama repositori."}
	case project.NeedsServer:
		return &ClientError{"Proyek ini menjalankan server sendiri, jadi perlu paket Backend. Untuk landing page, ekspor sebagai berkas statis atau sertakan Dockerfile."}
	case project.Dockerfile == "":
		return nil
	}
	return c.upload(ctx, siteDir(s)+"/src/Dockerfile", project.Dockerfile)
}

// maxMainFiles is more than "main-files" can send: 5000 names and ten files of
// at most 1 MB.
const maxMainFiles = 32 << 20

// limitedBuffer refuses more than max bytes, because clients decide how much
// their repository holds.
type limitedBuffer struct {
	bytes.Buffer
	max int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.Len()+len(p) > b.max {
		return 0, fmt.Errorf("more than %d bytes", b.max)
	}
	return b.Buffer.Write(p)
}

func untar(r io.Reader) (map[string][]byte, error) {
	files := map[string][]byte{}
	for archive := tar.NewReader(r); ; {
		header, err := archive.Next()
		if err == io.EOF {
			return files, nil
		}
		if err != nil {
			return nil, err
		}
		if header.Typeflag != tar.TypeReg {
			continue
		}
		content, err := io.ReadAll(archive)
		if err != nil {
			return nil, err
		}
		files[strings.TrimPrefix(header.Name, "./")] = content
	}
}

func (e SSHExecutor) Update(ctx context.Context, t Target, s Site, log LogFunc) error {
	compose, err := renderCompose(s)
	if err != nil {
		return err
	}
	return withNode(ctx, t, func(c *connection) error {
		log("info", "Menyiapkan versi baru", true)
		// The running version keeps its own compose.yml until the switch.
		if err := c.upload(ctx, siteDir(s)+"/compose.new.yml", compose); err != nil {
			return err
		}
		if err := c.uploadCaddy(ctx, s, false); err != nil {
			return err
		}
		source, repo, err := c.prepareSource(ctx, s, log)
		if err != nil {
			return err
		}
		if source == "build" {
			log("info", s.building(), true)
		}
		args := []string{"update", id(s), strconv.Itoa(s.port()), source, repo, s.Hosts[0]}
		if s.Files != nil {
			args = append(append(args, strconv.Itoa(s.Files.LimitMB)), s.Files.Folders...)
		}
		lines := output(log)
		return s.explain(c.script(ctx, func(line string) {
			if message, known := updateSteps[line]; known {
				log("info", message, true)
				return
			}
			lines(line)
		}, args...))
	})
}

var updateSteps = map[string]string{
	"@step check":  stepCheck,
	"@step switch": stepSwitch,
}

const (
	stepCheck  = "Memeriksa versi baru, versi lama tetap melayani pengunjung"
	stepSwitch = "Mengalihkan pengunjung ke versi baru"
)

func (e SSHExecutor) CheckUpdate(ctx context.Context, t Target, s Site) (v Versions, err error) {
	source, _ := s.source()
	err = withNode(ctx, t, func(c *connection) error {
		return s.explain(c.script(ctx, func(line string) {
			if value, ok := strings.CutPrefix(line, "current="); ok {
				v.Current = value
			}
			if value, ok := strings.CutPrefix(line, "latest="); ok {
				v.Latest = value
			}
		}, "update-check", id(s), source, s.RepoOrImage))
	})
	if err == nil && v.Latest == "" {
		err = errors.New("the node did not report the newest version")
	}
	return v, err
}

func resumeOld(ctx context.Context, t Target, s Site, log LogFunc) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	err := withNode(ctx, t, func(c *connection) error { return c.script(ctx, output(log), "web-start", id(s)) })
	if err != nil {
		log("error", fmt.Sprintf("the application on the old node could not be started again: %v", err), false)
	}
}

var clientErrors = map[int]string{
	20: "Dockerfile tidak ditemukan di folder utama proyek.",
	21: "Repositori Git tidak bisa diunduh. Periksa alamatnya dan pastikan repositorinya publik.",
	22: "Aplikasi gagal dibangun. Periksa log di atas.",
	23: "Aplikasi tidak membuka port yang diatur. Periksa port dan log aplikasi di atas.",
	26: "Penyimpanan berkas penuh. Hapus berkas lewat aplikasi Anda, lalu deploy ulang.",
	28: "Folder yang disimpan tidak bisa dipakai. Periksa daftar folder di pengaturan aplikasi.",
	24: "Image Docker tidak bisa diunduh. Periksa namanya dan pastikan image-nya publik.",
	25: "Kode ini berisi penambang kripto (mining), yang dilarang di Hey Cloud. Kalau ini keliru, hubungi kami lewat tiket bantuan.",
	29: "Versi baru menjawab dengan error, sedangkan versi lama tidak. Periksa log aplikasi di atas.",
	27: "Versi baru berhenti sendiri tak lama setelah dijalankan. Periksa log aplikasi di atas.",
}

// explain turns the exit codes of node.sh into advice for clients who bring
// their own code. On template pages the same failures are ours to solve.
func (s Site) explain(err error) error {
	var exit *ssh.ExitError
	if s.Template != domain.TemplatePage && errors.As(err, &exit) {
		if message, known := clientErrors[exit.ExitStatus()]; known {
			return &ClientError{message}
		}
	}
	return err
}

func (e SSHExecutor) Restart(ctx context.Context, t Target, s Site, log LogFunc) error {
	return withNode(ctx, t, func(c *connection) error {
		return s.explain(c.script(ctx, output(log), "restart", id(s), strconv.Itoa(s.port())))
	})
}

func (e SSHExecutor) Suspend(ctx context.Context, t Target, s Site, log LogFunc) error {
	return withNode(ctx, t, func(c *connection) error {
		if !s.isDatabase() {
			if err := c.uploadCaddy(ctx, s, true); err != nil {
				return err
			}
		}
		return c.script(ctx, output(log), "suspend", id(s))
	})
}

func (e SSHExecutor) Unsuspend(ctx context.Context, t Target, s Site, log LogFunc) error {
	return withNode(ctx, t, func(c *connection) error {
		if !s.isDatabase() {
			if err := c.uploadCaddy(ctx, s, false); err != nil {
				return err
			}
		}
		return s.explain(c.script(ctx, output(log), "unsuspend", id(s), strconv.Itoa(s.port())))
	})
}

func (e SSHExecutor) Configure(ctx context.Context, t Target, s Site, suspended bool, log LogFunc) error {
	return withNode(ctx, t, func(c *connection) error {
		if err := c.uploadCaddy(ctx, s, suspended); err != nil {
			return err
		}
		return c.script(ctx, output(log), "configure", id(s))
	})
}

func (e SSHExecutor) Teardown(ctx context.Context, t Target, s Site, log LogFunc) error {
	return withNode(ctx, t, func(c *connection) error {
		return c.script(ctx, output(log), "teardown", id(s))
	})
}

func (SSHExecutor) CheckDatabases(ctx context.Context, t Target, limits []DatabaseLimit) ([]DatabaseUsage, error) {
	args := []string{"db-check"}
	for _, l := range limits {
		args = append(args, fmt.Sprintf("%d:%d", l.DeploymentID, l.LimitMB))
	}
	out := []DatabaseUsage{}
	err := withNode(ctx, t, func(c *connection) error {
		return c.script(ctx, func(line string) {
			var u DatabaseUsage
			var over int
			if n, _ := fmt.Sscanf(line, "db %d %d %d", &u.DeploymentID, &u.UsedMB, &over); n == 3 {
				u.OverLimit = over == 1
				out = append(out, u)
			}
		}, args...)
	})
	return out, err
}

func (SSHExecutor) ExportDatabase(ctx context.Context, t Target, deploymentID int64, w io.Writer) error {
	return withNode(ctx, t, func(c *connection) error {
		return c.pipe(ctx, nil, w, "db-backup", strconv.FormatInt(deploymentID, 10))
	})
}

func (SSHExecutor) ImportDatabase(ctx context.Context, t Target, deploymentID int64, r io.Reader) error {
	return withNode(ctx, t, func(c *connection) error {
		return c.pipe(ctx, r, io.Discard, "db-restore", strconv.FormatInt(deploymentID, 10))
	})
}

func (SSHExecutor) CheckFiles(ctx context.Context, t Target, deploymentIDs []int64) ([]FilesUsage, error) {
	args := []string{"files-check"}
	for _, n := range deploymentIDs {
		args = append(args, strconv.FormatInt(n, 10))
	}
	out := []FilesUsage{}
	err := withNode(ctx, t, func(c *connection) error {
		return c.script(ctx, func(line string) {
			var u FilesUsage
			if n, _ := fmt.Sscanf(line, "files %d %d", &u.DeploymentID, &u.UsedMB); n == 2 {
				u.Folders = strings.Fields(line)[3:]
				out = append(out, u)
			}
		}, args...)
	})
	return out, err
}

func (SSHExecutor) LimitFiles(ctx context.Context, t Target, deploymentID int64, limitMB int) error {
	return withNode(ctx, t, func(c *connection) error {
		return c.pipe(ctx, nil, io.Discard, "files-limit", strconv.FormatInt(deploymentID, 10), strconv.Itoa(limitMB))
	})
}

func (SSHExecutor) FilesState(ctx context.Context, t Target, deploymentID int64) (string, error) {
	var out bytes.Buffer
	err := withNode(ctx, t, func(c *connection) error {
		return c.pipe(ctx, nil, &out, "files-state", strconv.FormatInt(deploymentID, 10))
	})
	state, _, _ := strings.Cut(out.String(), " ")
	return state, err
}

func (SSHExecutor) ExportFiles(ctx context.Context, t Target, deploymentID int64, w io.Writer) error {
	return withNode(ctx, t, func(c *connection) error {
		return c.pipe(ctx, nil, w, "files-backup", strconv.FormatInt(deploymentID, 10))
	})
}

func (SSHExecutor) ImportFiles(ctx context.Context, t Target, deploymentID int64, limitMB int, r io.Reader) error {
	return withNode(ctx, t, func(c *connection) error {
		return c.pipe(ctx, r, io.Discard, "files-import", strconv.FormatInt(deploymentID, 10), strconv.Itoa(limitMB))
	})
}

func (SSHExecutor) CheckSSL(ctx context.Context, ip, host string) error {
	return checkTLS(ctx, net.JoinHostPort(ip, "443"), host)
}

func (e SSHExecutor) caddyfile() (string, error) {
	return renderConfig("Caddyfile.tmpl", map[string]any{"Email": e.ACMEEmail})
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

var ansiCodes = regexp.MustCompile(`\x1b\[[0-9;?]*[A-Za-z]`)

// output logs what node.sh prints. It marks lines that belong to the client.
func output(log LogFunc) func(string) {
	return func(line string) {
		if own, ok := strings.CutPrefix(line, "@client"); ok {
			if own = strings.TrimSpace(ansiCodes.ReplaceAllString(own, "")); own != "" {
				log("output", own, true)
			}
			return
		}
		log("info", line, false)
	}
}
