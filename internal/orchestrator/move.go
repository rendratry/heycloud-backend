package orchestrator

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"
)

// A live move brings a running service to another node:
//
//  1. PrepareMove copies everything while the old node keeps serving: the very
//     image that runs, settings, certificates, files and a first dump of the
//     database. Loading that dump shows that it works, and how long it takes.
//  2. SwitchMove lets the old node forward visitors to the new one, which keeps
//     them waiting while the service stops and the last changes are copied. Both
//     nodes then count what they have. commit is called before the first visitor
//     gets in.
//  3. OpenMove lets them in. Relay then makes the old node only forward visitors
//     with the old address, until Teardown.
//
// Up to the commit nothing was written on the new node by a visitor, so
// RevertMove can go back to the old one without losing anything. After it, only
// OpenMove can go on. Each step can be repeated.

// MoveExecutor is the part of NodeExecutor for live moves.
type MoveExecutor interface {
	PrepareMove(ctx context.Context, m Move, log LogFunc) (MovePlan, error)
	// SwitchMove returns commit's error as it is.
	SwitchMove(ctx context.Context, m Move, plan MovePlan, commit func() error, log LogFunc) error
	OpenMove(ctx context.Context, m Move, log LogFunc) error
	// RevertMove brings the service back on the old node.
	RevertMove(ctx context.Context, m Move, log LogFunc) error
	// Relay stops the service on the old node, which forwards visitors from then
	// on. It is repeated after the hostnames or the access list changed.
	Relay(ctx context.Context, m Move, log LogFunc) error
}

// Move is a service on its way to another node. Database and Files in Site are
// set when there is such data on the old node.
type Move struct {
	Site
	From, To Target
	// Suspended services move without being started.
	Suspended bool
	// Paused is called when visitors start to wait, and when they are served
	// again. It is never called when nobody has to wait.
	Paused func(waiting bool)
}

func (m Move) paused(waiting bool) {
	if m.Paused != nil && !m.Suspended && m.keepsData() {
		m.Paused(waiting)
	}
}

// keepsData tells whether visitors can change something that is not in a
// database of ours. Only then they have to wait for the last changes.
func (m Move) keepsData() bool { return m.Database != nil || m.Files != nil }

// MovePlan is what PrepareMove found out.
type MovePlan struct {
	// Port is the one the running version listens on. Settings that were saved
	// but not deployed may name another.
	Port string
	// Status is how the running version answers, such as "200".
	Status string
	// Pause is how long the last copy will take, going by the first.
	Pause  time.Duration
	SizeMB int
}

// Reasons why a move cannot go ahead, for the console.
const (
	MoveUnreachableOld = "old_unreachable"
	MoveUnreachableNew = "new_unreachable"
	MoveBlocked        = "nodes_blocked"
	MoveArchitecture   = "architecture"
	MoveNoSpace        = "no_space"
	MoveNoCertificate  = "no_certificate"
	MoveDataDiffers    = "data_differs"
)

// MoveError is a failure with a reason that the superadmin can act on.
type MoveError struct {
	Code string
	Err  error
}

func (e *MoveError) Error() string { return e.Err.Error() }
func (e *MoveError) Unwrap() error { return e.Err }

func moveFailed(code, format string, args ...any) error {
	return &MoveError{code, fmt.Errorf(format, args...)}
}

// moveRoomMB stays free on the new node.
const moveRoomMB = 2048

type moveNodes struct{ old, new *connection }

func (n moveNodes) Close() { n.old.Close(); n.new.Close() }

func (m Move) dial(ctx context.Context) (moveNodes, error) {
	from, err := dial(ctx, m.From)
	if err != nil {
		return moveNodes{}, moveFailed(MoveUnreachableOld, "reach the old node: %w", err)
	}
	to, err := dial(ctx, m.To)
	if err != nil {
		from.Close()
		return moveNodes{}, moveFailed(MoveUnreachableNew, "reach the new node: %w", err)
	}
	return moveNodes{from, to}, nil
}

// ask returns what a node.sh command prints.
func (c *connection) ask(ctx context.Context, args ...string) (string, error) {
	var out bytes.Buffer
	err := c.pipe(ctx, nil, &out, args...)
	return strings.TrimSpace(out.String()), err
}

func (c *connection) values(ctx context.Context, args ...string) (map[string]string, error) {
	out, err := c.ask(ctx, args...)
	values := map[string]string{}
	for line := range strings.Lines(out) {
		if k, v, ok := strings.Cut(strings.TrimSpace(line), "="); ok {
			values[k] = v
		}
	}
	return values, err
}

func megabytes(s string) int { n, _ := strconv.Atoi(s); return n }

func (m Move) hold(ctx context.Context, c *connection) error {
	conf, err := renderConfig("site.caddy.tmpl", map[string]any{"ID": m.DeploymentID, "Hosts": m.Hosts, "Port": m.port(),
		"Suspended": m.Suspended, "RelayFrom": m.From.IP, "Hold": !m.Suspended})
	return m.activate(ctx, c, conf, err)
}

func (m Move) relay(ctx context.Context, c *connection) error {
	conf, err := renderConfig("site.caddy.tmpl", map[string]any{"Hosts": m.Hosts, "RelayTo": net.JoinHostPort(m.To.IP, "443"), "Port": 0})
	return m.activate(ctx, c, conf, err)
}

func (m Move) activate(ctx context.Context, c *connection, conf string, err error) error {
	if err == nil {
		err = c.upload(ctx, nodeRoot+"/caddy/sites/"+id(m.Site)+".caddy.new", conf)
	}
	if err == nil {
		_, err = c.ask(ctx, "configure", id(m.Site))
	}
	return err
}

func (m Move) relayGate(ctx context.Context, c *connection) error {
	conf, err := renderGateTo(m.Site, net.JoinHostPort(m.To.IP, strconv.Itoa(m.Database.Public.Port)))
	if err != nil {
		return err
	}
	return c.upload(ctx, siteDir(m.Site)+"/gate/nginx.conf", conf)
}

func (m Move) mode() string {
	if m.Suspended {
		return "create"
	}
	return "run"
}

// running gives the site the port that its running version uses.
func (m Move) running(plan MovePlan) Move {
	if port, err := strconv.Atoi(plan.Port); err == nil && m.ownCode() {
		m.Port = port
	}
	return m
}

func (e SSHExecutor) PrepareMove(ctx context.Context, m Move, log LogFunc) (plan MovePlan, err error) {
	n, err := m.dial(ctx)
	if err != nil {
		return plan, err
	}
	defer n.Close()
	site := id(m.Site)
	// What an earlier attempt left behind is not complete.
	if err := n.new.script(ctx, func(string) {}, "teardown", site); err != nil {
		return plan, fmt.Errorf("clean up the new node: %w", err)
	}
	host := ""
	if len(m.Hosts) > 0 {
		host = m.Hosts[0]
	}
	info, err := n.old.values(ctx, "move-info", site, host)
	if err != nil {
		return plan, err
	}
	room, err := n.new.values(ctx, "move-room")
	if err != nil {
		return plan, err
	}
	if info["arch"] != room["arch"] {
		return plan, moveFailed(MoveArchitecture, "the old node is %s and the new one %s, so the application cannot run there", info["arch"], room["arch"])
	}
	image, db, files := megabytes(info["image_mb"]), megabytes(info["db_mb"]), megabytes(info["files_mb"])
	plan = MovePlan{Port: info["port"], Status: info["status"], SizeMB: image + db + files + megabytes(info["site_mb"])}
	m = m.running(plan)
	// The image and the database are there twice while they are unpacked.
	if need := 2*image + 2*db + files + megabytes(info["site_mb"]) + moveRoomMB; megabytes(room["free_mb"]) < need {
		return plan, moveFailed(MoveNoSpace, "the new node has %s MB free and needs %d MB", room["free_mb"], need)
	}

	log("info", fmt.Sprintf("copying %d MB to the new node while the service keeps running", plan.SizeMB), false)
	if err := copyData(ctx, n.old, []string{"move-pack", site}, n.new, []string{"move-unpack", site}); err != nil {
		return plan, fmt.Errorf("copy the site folder: %w", err)
	}
	if m.isDatabase() {
		gate, err := renderGate(m.Site)
		if err != nil {
			return plan, err
		}
		if err := n.new.upload(ctx, siteDir(m.Site)+"/gate/nginx.conf", gate); err != nil {
			return plan, err
		}
	} else if err := copyData(ctx, n.old, []string{"move-image", site}, n.new, []string{"move-image-load", site}); err != nil {
		return plan, fmt.Errorf("copy the image: %w", err)
	}
	if !m.isDatabase() {
		// This may be the first website there.
		caddyfile, err := e.caddyfile()
		if err != nil {
			return plan, err
		}
		if err := n.new.upload(ctx, nodeRoot+"/caddy/Caddyfile", caddyfile); err != nil {
			return plan, err
		}
	}
	if err := n.new.script(ctx, output(log), "move-prepare", site, m.subnet()); err != nil {
		return plan, fmt.Errorf("prepare the new node: %w", err)
	}
	if err := e.checkReach(ctx, m, n, log); err != nil {
		return plan, err
	}

	if m.Files != nil {
		log("info", "copying files", false)
		if err := copyData(ctx, n.old, []string{"move-files", site}, n.new, []string{"files-import", site, strconv.Itoa(m.Files.LimitMB)}); err != nil {
			return plan, fmt.Errorf("copy the files: %w", err)
		}
	}
	if m.Database != nil {
		if m.Suspended {
			if err := n.old.script(ctx, output(log), "move-db-start", site); err != nil {
				return plan, err
			}
		}
		log("info", "rehearsing the move of the database", false)
		start := time.Now()
		if err := copyData(ctx, n.old, []string{"db-backup", site}, n.new, []string{"db-restore", site}); err != nil {
			return plan, fmt.Errorf("copy the database: %w", err)
		}
		plan.Pause = time.Since(start)
	}
	return plan, nil
}

// checkReach makes sure that visitors can come in through the new node, before
// any of them is sent there.
func (e SSHExecutor) checkReach(ctx context.Context, m Move, n moveNodes, log LogFunc) error {
	site, port := id(m.Site), "443"
	if m.isDatabase() {
		port = strconv.Itoa(m.Database.Public.Port)
	} else {
		err := copyData(ctx, n.old, append([]string{"move-certs", site}, m.Hosts...), n.new, []string{"move-certs-load", site})
		if err != nil {
			return moveFailed(MoveNoCertificate, "copy the SSL certificates: %w", err)
		}
		if err := m.hold(ctx, n.new); err != nil {
			return err
		}
		for _, host := range m.Hosts {
			if err := e.awaitCertificate(ctx, m.To.IP, host); err != nil {
				return moveFailed(MoveNoCertificate, "%s over HTTPS on the new node: %w", host, err)
			}
		}
	}
	if m.Suspended && m.isDatabase() {
		return nil // its gate on the old node is stopped
	}
	if _, err := n.old.ask(ctx, "move-reach", site, m.To.IP, port); err != nil {
		return moveFailed(MoveBlocked, "the old node cannot reach port %s of the new one: %w", port, err)
	}
	log("info", "visitors can reach the new node", false)
	return nil
}

func (e SSHExecutor) awaitCertificate(ctx context.Context, ip, host string) (err error) {
	for range 5 {
		if err = e.CheckSSL(ctx, ip, host); err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
	return err
}

func (e SSHExecutor) SwitchMove(ctx context.Context, m Move, plan MovePlan, commit func() error, log LogFunc) error {
	n, err := m.dial(ctx)
	if err != nil {
		return err
	}
	defer n.Close()
	m = m.running(plan)
	site := id(m.Site)
	if m.keepsData() {
		if !m.Suspended {
			m.paused(true)
			if !m.isDatabase() {
				if err := m.relay(ctx, n.old); err != nil {
					return fmt.Errorf("forward visitors: %w", err)
				}
			}
			if err := n.old.script(ctx, output(log), "move-drain", site); err != nil {
				return fmt.Errorf("stop the service on the old node: %w", err)
			}
		}
		log("info", "copying the last changes", false)
		if err := m.copyLast(ctx, n); err != nil {
			return err
		}
	}
	if !m.isDatabase() {
		err := n.new.script(ctx, output(log), "move-start", site, strconv.Itoa(m.port()), m.Hosts[0], plan.Status, m.mode())
		if err != nil {
			return fmt.Errorf("start the service on the new node: %w", err)
		}
	}
	return commit()
}

// copyLast brings what changed since PrepareMove, and compares both nodes.
func (m Move) copyLast(ctx context.Context, n moveNodes) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	jobs := []func() error{}
	if m.Database != nil {
		jobs = append(jobs, func() error {
			if err := copyData(ctx, n.old, []string{"db-backup", id(m.Site)}, n.new, []string{"db-restore", id(m.Site)}); err != nil {
				return fmt.Errorf("copy the database: %w", err)
			}
			return m.compare(ctx, n, "database", "move-db-sum")
		})
	}
	if m.Files != nil {
		jobs = append(jobs, func() error {
			for _, step := range [][2]string{{"move-files-names", "move-files-prune"}, {"move-files-changes", "move-files-load"}} {
				if err := copyData(ctx, n.old, []string{step[0], id(m.Site)}, n.new, []string{step[1], id(m.Site)}); err != nil {
					return fmt.Errorf("copy the last files: %w", err)
				}
			}
			return m.compare(ctx, n, "files", "move-files-sum")
		})
	}
	return together(cancel, jobs...)
}

func (m Move) compare(ctx context.Context, n moveNodes, what, command string) error {
	var sums [2]string
	ask := func(i int, c *connection) func() error {
		return func() (err error) {
			sums[i], err = c.ask(ctx, command, id(m.Site))
			return err
		}
	}
	if err := together(func() {}, ask(0, n.old), ask(1, n.new)); err != nil {
		return fmt.Errorf("compare the %s: %w", what, err)
	}
	if sums[0] != sums[1] || sums[0] == "" {
		return moveFailed(MoveDataDiffers, "the %s on the new node is not the same as on the old one", what)
	}
	return nil
}

// together runs jobs at the same time, and stops the others when one fails.
func together(stop func(), jobs ...func() error) error {
	var (
		wg    sync.WaitGroup
		once  sync.Once
		first error
	)
	for _, job := range jobs {
		wg.Go(func() {
			if err := job(); err != nil {
				once.Do(func() { first = err; stop() })
			}
		})
	}
	wg.Wait()
	return first
}

func (e SSHExecutor) OpenMove(ctx context.Context, m Move, log LogFunc) error {
	return withNode(ctx, m.To, func(c *connection) error {
		if !m.isDatabase() {
			// The port of the running version, see running.
			port, err := c.ask(ctx, "move-port", id(m.Site))
			if err != nil {
				return err
			}
			m = m.running(MovePlan{Port: port})
			m.RelayFrom = m.From.IP
			if err := c.uploadCaddy(ctx, m.Site, m.Suspended); err != nil {
				return err
			}
		}
		if err := c.script(ctx, output(log), "move-open", id(m.Site), m.mode()); err != nil {
			return err
		}
		m.paused(false)
		return nil
	})
}

func (e SSHExecutor) RevertMove(ctx context.Context, m Move, log LogFunc) error {
	if m.Suspended {
		return e.Suspend(ctx, m.From, m.Site, log)
	}
	err := withNode(ctx, m.From, func(c *connection) error {
		if !m.isDatabase() {
			// Its configuration may already forward, without naming the port.
			port, err := c.ask(ctx, "move-port", id(m.Site))
			if err != nil {
				return err
			}
			m = m.running(MovePlan{Port: port})
			if err := c.uploadCaddy(ctx, m.Site, false); err != nil {
				return err
			}
		}
		return c.script(ctx, output(log), "unsuspend", id(m.Site), strconv.Itoa(m.port()))
	})
	if err != nil || m.isDatabase() || !m.keepsData() {
		return err
	}
	// The service is back. Visitors who are still held are only late, so a
	// failure here changes nothing.
	err = withNode(ctx, m.To, func(c *connection) error {
		conf, err := renderConfig("site.caddy.tmpl", map[string]any{"Hosts": m.Hosts, "RelayTo": net.JoinHostPort(m.From.IP, "443"), "Port": m.port()})
		if err != nil {
			return err
		}
		if err := c.upload(ctx, siteDir(m.Site)+"/return.caddy", conf); err != nil {
			return err
		}
		return c.script(ctx, output(log), "move-return", id(m.Site))
	})
	if err != nil {
		log("warn", "visitors who waited on the new node may see an error: "+err.Error(), false)
	}
	return nil
}

func (e SSHExecutor) Relay(ctx context.Context, m Move, log LogFunc) error {
	return withNode(ctx, m.From, func(c *connection) (err error) {
		if m.isDatabase() {
			err = m.relayGate(ctx, c)
		} else {
			err = m.relay(ctx, c)
		}
		if err != nil {
			return err
		}
		return c.script(ctx, output(log), "move-retire", id(m.Site), m.mode())
	})
}
