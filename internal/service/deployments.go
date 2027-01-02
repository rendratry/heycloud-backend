package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rendratry/heycloud-backend/internal/backup"
	"github.com/rendratry/heycloud-backend/internal/dns"
	"github.com/rendratry/heycloud-backend/internal/domain"
	"github.com/rendratry/heycloud-backend/internal/orchestrator"
	"github.com/rendratry/heycloud-backend/internal/repository"
	"github.com/rendratry/heycloud-backend/internal/sitepage"
)

const (
	provisionTimeout = 15 * time.Minute
	// moveTimeout applies when data is copied to another node first.
	moveTimeout     = 90 * time.Minute
	actionTimeout   = 3 * time.Minute
	pickupInterval  = 15 * time.Second
	sslRecheck      = 5 * time.Minute
	databaseRecheck = 5 * time.Minute
)

// actionDomain only exists in the job queue; its logs are health checks.
const actionDomain = "domain"

type job struct {
	id     int64
	action string
	// unpaid suspends for a missed renewal, or resumes after it was paid.
	unpaid bool
	// miningCase suspends because of this case, decided by a member of staff.
	miningCase, decidedBy int64
}

// Deployments owns the state machine and the worker pool. Queued work lives in
// MySQL, so it survives restarts. Run one API process per database: startup
// recovery assumes nobody else is provisioning.
type Deployments struct {
	Store    *repository.Store
	Nodes    *Nodes
	Executor orchestrator.NodeExecutor
	Uploads  *Uploads
	Photos   *Photos
	Mail     *Mail
	GitHub   *GitHub
	// DNS is nil when records are made by hand.
	DNS *dns.Cloudflare
	// Resolver is nil when custom domains are simulated: they connect at once.
	Resolver Resolver
	// Backups is nil while no storage for them is set.
	Backups *backup.Vault
	// RetentionDays applies to databases without the backup add-on. Only staff
	// can use those backups, to bring back a lost server.
	RetentionDays int
	// FilesRetentionDays is shorter, because files take more space.
	FilesRetentionDays int
	SitesDomain        string
	Workers            int
	// SSLAttempts and SSLWait bound the certificate check after provisioning.
	SSLAttempts int
	SSLWait     time.Duration

	jobs chan job
	// databasesDue asks for a check now, instead of at the next interval.
	databasesDue chan struct{}
	movesDue     chan struct{} // the same for moves
	queuedDue    chan struct{} // and for queued work
	// moveTrouble holds the last problem of a move that is tried again.
	moveTrouble sync.Map
	cancelMoves sync.Map      // move id -> context.CancelCauseFunc
	filesDue    chan struct{} // the same for files
	updating    sync.Map      // ids of the deployments with a running update
	locks       sync.Map      // deployment id -> *sync.Mutex
	// dataLocks keep a backup from reading a database during a restore.
	dataLocks   sync.Map // deployment id -> *sync.Mutex
	backupMu    sync.Mutex
	backupNodes map[int64]bool // nodes with a running backup
	wg          sync.WaitGroup
	// foreignNames are subdomains the zone uses for something else.
	foreignNames atomic.Pointer[map[string]bool]
}

// Start launches the workers. They stop when ctx is cancelled; Wait blocks
// until they are done.
func (s *Deployments) Start(ctx context.Context) error {
	s.jobs = make(chan job, 256)
	s.databasesDue = make(chan struct{}, 1)
	s.filesDue = make(chan struct{}, 1)
	s.movesDue = make(chan struct{}, 1)
	s.queuedDue = make(chan struct{}, 1)
	if err := s.Store.RecoverMoves(ctx); err != nil {
		return err
	}
	n, err := s.Store.RequeueInterrupted(ctx)
	if err != nil {
		return err
	}
	if n > 0 {
		slog.Warn("requeued interrupted deployments", "count", n)
	}
	for range s.Workers {
		s.wg.Go(func() {
			for {
				select {
				case <-ctx.Done():
					return
				case j := <-s.jobs:
					s.process(ctx, j)
				}
			}
		})
	}
	s.wg.Go(func() { everyOr(ctx, pickupInterval, s.queuedDue, s.pickUpQueued) })
	s.wg.Go(func() { everyOr(ctx, pickupInterval, s.movesDue, s.RunMoves) })
	s.wg.Go(func() { every(ctx, relayRecheck, s.CheckRelays) })
	s.wg.Go(func() { every(ctx, sslRecheck, s.recheckSSL) })
	s.wg.Go(func() { everyOr(ctx, databaseRecheck, s.databasesDue, s.CheckDatabases) })
	s.wg.Go(func() { everyOr(ctx, databaseRecheck, s.filesDue, s.CheckFiles) })
	s.wg.Go(func() { every(ctx, domainRecheck, s.SyncDomains) })
	s.wg.Go(func() { every(ctx, accessRecheck, s.SyncAccess) })
	if s.DNS != nil {
		s.wg.Go(func() { every(ctx, dnsRecheck, s.SyncDNS) })
	}
	if s.Backups != nil {
		return s.startBackups(ctx)
	}
	return nil
}

func (s *Deployments) Wait() { s.wg.Wait() }

func every(ctx context.Context, interval time.Duration, fn func(context.Context) error) {
	everyOr(ctx, interval, nil, fn)
}

// everyOr also runs when something arrives on now.
func everyOr(ctx context.Context, interval time.Duration, now <-chan struct{}, fn func(context.Context) error) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if err := fn(ctx); err != nil && ctx.Err() == nil {
			slog.Error("background task failed", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-now:
		}
	}
}

func (s *Deployments) pickUpQueued(ctx context.Context) error {
	ids, err := s.Store.QueuedDeployments(ctx)
	for _, id := range ids {
		s.wake(id)
	}
	if err != nil {
		return err
	}
	ids, err = s.Store.QueuedUpdates(ctx)
	for _, id := range ids {
		s.wakeUpdate(id)
	}
	if err != nil {
		return err
	}
	return s.DeployPushed(ctx)
}

// wake asks for a queued deployment to be processed now. Dropping the request
// is safe, because pickUpQueued finds it again.
func (s *Deployments) wake(id int64) {
	select {
	case s.jobs <- job{id: id, action: domain.ActionProvision}:
	default:
	}
}

// Provision queues a failed deployment again, or redeploys an active one.
func (s *Deployments) Provision(ctx context.Context, id int64) error {
	d, err := s.Store.DeploymentByID(ctx, id)
	if err != nil {
		return orNotFound(err, "deployment")
	}
	if d.Status != domain.StatusFailed && d.Status != domain.StatusActive {
		return domain.E(domain.KindConflict, "invalid_state", "a %s deployment cannot be provisioned", d.Status)
	}
	if d.Status == domain.StatusActive && d.IsUpdating() {
		return errUpdating
	}
	ok, err := s.Store.Transition(ctx, id, d.Status, domain.StatusQueued)
	if err != nil {
		return err
	}
	if !ok {
		return domain.E(domain.KindConflict, "invalid_state", "the deployment changed, reload and try again")
	}
	s.wake(id)
	return nil
}

var requiredStatus = map[string]domain.DeploymentStatus{
	domain.ActionRestart:   domain.StatusActive,
	domain.ActionSuspend:   domain.StatusActive,
	domain.ActionUnsuspend: domain.StatusSuspended,
}

// Request starts a restart, suspend or unsuspend in the background.
func (s *Deployments) Request(ctx context.Context, id int64, action string) error {
	d, err := s.Store.DeploymentByID(ctx, id)
	if err != nil {
		return orNotFound(err, "deployment")
	}
	if d.Status != requiredStatus[action] {
		return domain.E(domain.KindConflict, "invalid_state", "cannot %s a %s deployment", action, d.Status)
	}
	// A suspension waits until the update is done, so that nothing starts again.
	if action == domain.ActionRestart && d.IsUpdating() {
		return errUpdating
	}
	if moving, err := s.Store.IsMoving(ctx, id); err != nil {
		return err
	} else if moving {
		return errMoving
	}
	if action == domain.ActionUnsuspend {
		// It would be suspended again within minutes.
		if unpaid, err := s.Store.IsCutOff(ctx, id); err != nil {
			return err
		} else if unpaid {
			return domain.E(domain.KindConflict, "renewal_unpaid", "the renewal is not paid; mark its invoice as paid to bring the service back")
		}
	}
	return s.enqueue(job{id: id, action: action})
}

func (s *Deployments) enqueue(j job) error {
	select {
	case s.jobs <- j:
		return nil
	default:
		return domain.E(domain.KindUnavailable, "queue_full", "too many jobs are waiting, try again shortly")
	}
}

// Rename saves a new site name and republishes sites whose page shows it.
func (s *Deployments) Rename(ctx context.Context, d domain.Deployment, name string) error {
	if d.Status == domain.StatusQueued || d.Status == domain.StatusProvisioning {
		return domain.E(domain.KindConflict, "invalid_state", "wait until the current deployment finishes")
	}
	if err := s.Store.RenameSite(ctx, d.ID, name); err != nil {
		return err
	}
	if d.Status == domain.StatusActive && d.TemplateType == domain.TemplatePage && name != d.SiteName {
		return s.Provision(ctx, d.ID)
	}
	return nil
}

// SaveContent stores what the client filled in and republishes a live site.
func (s *Deployments) SaveContent(ctx context.Context, d domain.Deployment, in domain.Content) error {
	if d.TemplateType != domain.TemplatePage || d.TemplateID == nil {
		return domain.E(domain.KindConflict, "no_content", "this site is not made from a page template")
	}
	// A suspended site is not redeployed when it returns, so it would keep the
	// old page.
	if d.Status != domain.StatusPendingPayment && d.Status != domain.StatusActive && d.Status != domain.StatusFailed {
		return domain.E(domain.KindConflict, "invalid_state", "the content of a %s deployment cannot be changed", d.Status)
	}
	t, err := s.Store.SiteTemplateByID(ctx, *d.TemplateID)
	if err != nil {
		return err
	}
	content, err := sitepage.Clean(t.Fields, in)
	if err != nil {
		return err
	}
	if err := s.Photos.SaveContent(ctx, d.ID, t.Fields, content); err != nil {
		return err
	}
	if d.Status == domain.StatusActive {
		return s.Provision(ctx, d.ID)
	}
	return nil
}

func (s *Deployments) process(ctx context.Context, j job) {
	if j.action == actionDomain {
		if err := s.syncDomain(ctx, j.id); err != nil && ctx.Err() == nil {
			slog.Error("cannot update the custom domain", "deployment_id", j.id, "error", err)
		}
		return
	}
	if j.action == actionAccess {
		if err := s.applyAccess(ctx, j.id); err != nil && ctx.Err() == nil {
			slog.Error("cannot apply the access list", "deployment_id", j.id, "error", err)
		}
		return
	}
	// These are asked for again later. Waiting for an update would keep every
	// worker busy with the same deployment.
	if _, busy := s.updating.Load(j.id); busy && (j.action == domain.ActionProvision || j.action == actionUpdate || j.unpaid) {
		return
	}
	if s.waitsForMove(ctx, j) {
		return
	}
	defer lock(&s.locks, j.id)()
	// One may have started before the lock was free.
	if s.waitsForMove(ctx, j) {
		return
	}
	defer func() {
		if p := recover(); p != nil {
			slog.Error("deployment job panicked", "deployment_id", j.id, "action", j.action, "panic", p)
			if j.action == actionUpdate {
				s.settleUpdate(ctx, domain.Deployment{ID: j.id}, fmt.Errorf("internal error: %v", p))
				return
			}
			s.settleFailure(ctx, j, nil, fmt.Errorf("internal error: %v", p))
		}
	}()
	if j.action == domain.ActionProvision {
		s.provision(ctx, j)
		return
	}
	if j.action == actionUpdate {
		s.update(ctx, j.id)
		return
	}
	s.act(ctx, j)
}

// lock takes the mutex of one deployment and returns how to release it.
func lock(locks *sync.Map, id int64) func() {
	value, _ := locks.LoadOrStore(id, &sync.Mutex{})
	mu := value.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

func (s *Deployments) logger(ctx context.Context, id int64, node *int64, action string) orchestrator.LogFunc {
	return func(level, message string, visible bool) {
		if r := []rune(message); len(r) > 2000 {
			message = string(r[:2000])
		}
		entry := domain.DeploymentLog{DeploymentID: id, NodeID: node, Action: action, Level: level, Message: message, IsClientVisible: visible}
		// Logs of a cancelled job still matter.
		if err := s.Store.AddLog(context.WithoutCancel(ctx), &entry); err != nil {
			slog.Error("cannot save deployment log", "deployment_id", id, "error", err)
		}
	}
}

// settleFailure records a failed provisioning run, or puts it back in the
// queue when the process is shutting down.
func (s *Deployments) settleFailure(ctx context.Context, j job, node *int64, cause error) {
	log := s.logger(ctx, j.id, node, j.action)
	to := domain.StatusFailed
	if ctx.Err() != nil {
		to = domain.StatusQueued
		log(domain.LevelWarn, "interrupted by a server restart, will resume", false)
	} else {
		log(domain.LevelError, cause.Error(), clientCause(cause))
	}
	if j.action != domain.ActionProvision {
		return
	}
	if to == domain.StatusFailed {
		message := "Proses belum berhasil. Tim Hey Cloud akan menindaklanjuti."
		if clientCause(cause) {
			message = "Proses belum berhasil. Perbaiki pengaturan atau kode aplikasi, lalu deploy ulang."
		}
		log(domain.LevelError, message, true)
	}
	if _, err := s.Store.Transition(context.WithoutCancel(ctx), j.id, domain.StatusProvisioning, to); err != nil {
		slog.Error("cannot save deployment status", "deployment_id", j.id, "error", err)
	}
}

func clientCause(err error) bool {
	var own *orchestrator.ClientError
	return errors.As(err, &own)
}

func (s *Deployments) provision(parent context.Context, j job) {
	// Claiming it clears the push.
	before, _ := s.Store.DeploymentByID(parent, j.id)
	claimed, err := s.Store.Transition(parent, j.id, domain.StatusQueued, domain.StatusProvisioning)
	if err != nil || !claimed {
		if err != nil {
			slog.Error("cannot claim deployment", "deployment_id", j.id, "error", err)
		}
		return
	}
	node, err := s.runProvision(parent, j.id)
	if err != nil {
		s.settleFailure(parent, j, node, err)
		s.tellPushFailed(parent, before)
		return
	}
	s.deployChanges(parent, j.id)
}

// deployChanges deploys again when a database or an upgrade was paid for while
// the service was busy or suspended.
func (s *Deployments) deployChanges(ctx context.Context, id int64) {
	d, err := s.Store.DeploymentByID(ctx, id)
	if err == nil && d.Status != domain.StatusActive {
		return
	}
	due := d.ResizedFrom != nil
	if err == nil && !due {
		var db repository.DatabaseRow
		db, err = s.Store.DatabaseOf(ctx, id)
		due = db.Status == domain.DatabaseQueued
	}
	if err == nil && due {
		err = s.Provision(ctx, id)
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		slog.Error("cannot deploy what was paid for", "deployment_id", id, "error", err)
	}
}

func (s *Deployments) runProvision(ctx context.Context, id int64) (*int64, error) {
	d, err := s.Store.DeploymentByID(ctx, id)
	if err != nil {
		return nil, err
	}
	pkg, err := s.Store.PackageByID(ctx, d.PackageID)
	if err != nil {
		return d.NodeID, err
	}
	if d.NodeID == nil {
		err := s.Store.InTx(ctx, func(tx *repository.Store) error {
			nodeID, err := autoAssign(ctx, tx, id, pkg.TargetNodeTag)
			d.NodeID = &nodeID
			return err
		})
		if err != nil {
			return nil, err
		}
	}
	if d.ResizedFrom != nil {
		if d, err = s.makeRoom(ctx, d, pkg); err != nil {
			return d.NodeID, err
		}
	}
	node, target, err := s.target(ctx, *d.NodeID)
	if err != nil {
		return d.NodeID, err
	}
	site, err := s.site(ctx, d, pkg)
	if err != nil {
		return d.NodeID, err
	}
	if d, err = s.attachRepository(ctx, d, &site); err != nil {
		return d.NodeID, err
	}
	if d.TemplateID != nil {
		t, err := s.Store.SiteTemplateByID(ctx, *d.TemplateID)
		if err != nil {
			return d.NodeID, err
		}
		if site.Page, err = sitepage.Render(t, d.SiteName, site.WhatsApp, d.Content); err != nil {
			return d.NodeID, err
		}
		site.Photos = s.Photos.ofSite(t, d)
	}
	if d.UploadID != nil {
		project, err := s.Uploads.Open(ctx, *d.UploadID)
		if err != nil {
			return d.NodeID, err
		}
		defer project.Close()
		site.Project = project
	}
	timeout := provisionTimeout
	db, err := s.attachDatabase(ctx, d, &site)
	if err != nil {
		return d.NodeID, err
	}
	if err := s.attachFiles(ctx, d, pkg, &site); err != nil {
		return d.NodeID, err
	}
	if db != nil && db.Restore != nil || d.FilesRestore != nil {
		defer lock(&s.dataLocks, id)()
		done, err := s.restoreAll(ctx, d, db, &site)
		if err != nil || done {
			return d.NodeID, err
		}
	}
	switch {
	case site.RestoreDatabase != nil || site.RestoreFiles != nil:
		timeout = restoreTimeout
	case site.MoveDatabaseFrom != nil || site.MoveFilesFrom != nil:
		timeout = moveTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	log := s.logger(ctx, id, d.NodeID, domain.ActionProvision)
	log(domain.LevelInfo, fmt.Sprintf("deploying to node %s (%s)", node.Name, node.IPAddress), false)
	logCommit(d, log)
	// A new site gets its record first, so that nobody caches a missing name and
	// the certificate can be issued at once. A migrating site keeps the old
	// address until the new node serves it.
	pointed := d.PreviousNodeID == nil && s.pointSubdomain(ctx, d, node, log)
	if err := s.Executor.Provision(ctx, target, site, log); err != nil {
		return d.NodeID, err
	}
	s.saveCommit(ctx, d)
	if db != nil {
		// From here on the application may write to this copy, so a retry must
		// not take the old one or the backup again.
		if err := s.Store.PlaceDatabase(ctx, db.ID, node.ID); err != nil {
			return d.NodeID, err
		}
		if d.IsDatabase() {
			if err := s.Store.AccessApplied(ctx, db.ID, db.AccessRevision); err != nil {
				return d.NodeID, err
			}
		} else if db.Status == domain.DatabaseQueued {
			log(domain.LevelInfo, "Database siap dan terhubung ke aplikasi", true)
		}
	}
	if site.Files != nil {
		if err := s.Store.PlaceFiles(ctx, id, node.ID, site.Files.LimitMB); err != nil {
			return d.NodeID, err
		}
		s.measureFiles(ctx, d, pkg)
	}
	if !pointed {
		s.pointSubdomain(ctx, d, node, log)
	}

	// A database without a backend brings its own certificate.
	ssl := domain.SSLActive
	if !d.IsDatabase() {
		log(domain.LevelInfo, "Memeriksa sertifikat SSL", true)
		ssl = s.awaitSSL(ctx, node.IPAddress, site.Hosts)
		if ssl == domain.SSLActive {
			log(domain.LevelInfo, "Sertifikat SSL aktif", true)
		} else {
			log(domain.LevelWarn, "Sertifikat SSL masih diproses", true)
		}
	}
	if err := s.Store.MarkDeployed(ctx, id, ssl); err != nil {
		return d.NodeID, err
	}
	if d.ResizedFrom != nil {
		if err := s.sizeDeployed(ctx, d, db, log); err != nil {
			return d.NodeID, err
		}
	}
	if err := s.Store.HostsPublished(ctx, d); err != nil {
		slog.Error("cannot save the published hostnames", "deployment_id", id, "error", err)
	}
	log(domain.LevelInfo, noun(d)+" aktif", true)
	if ssl == domain.SSLActive {
		s.announce(ctx, id)
	}
	if d.PreviousNodeID != nil {
		s.leavePreviousNode(ctx, d, site)
		s.recheckMovedDomain(ctx, d)
	}
	if d.CustomDomain != nil {
		s.wakeDomain(id)
	}
	return d.NodeID, nil
}

// announcedFor is how long after the order a service can be announced, so that
// older ones are not announced by a later deployment.
const announcedFor = 7 * 24 * time.Hour

// announce tells the client once that a new service can be opened. An email
// that fails must not fail the deployment.
func (s *Deployments) announce(ctx context.Context, id int64) {
	d, err := s.Store.DeploymentByID(ctx, id)
	if err == nil && d.Status == domain.StatusActive && time.Since(time.UnixMilli(d.CreatedAt)) < announcedFor {
		err = s.Mail.serviceOnline(ctx, s.Store, d, Hosts(d, s.SitesDomain))
	}
	if err != nil {
		slog.Error("cannot announce the service", "deployment_id", id, "error", err)
	}
}

func (s *Deployments) awaitSSL(ctx context.Context, ip string, hosts []string) string {
	for attempt := 0; attempt < s.SSLAttempts; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return domain.SSLPending
			case <-time.After(s.SSLWait):
			}
		}
		if s.allSecure(ctx, ip, hosts) {
			return domain.SSLActive
		}
	}
	return domain.SSLPending
}

func (s *Deployments) allSecure(ctx context.Context, ip string, hosts []string) bool {
	for _, h := range hosts {
		if s.Executor.CheckSSL(ctx, ip, h) != nil {
			return false
		}
	}
	return true
}

func (s *Deployments) recheckSSL(ctx context.Context) error {
	rows, err := s.Store.AwaitingSSL(ctx)
	if err != nil {
		return err
	}
	for _, d := range rows {
		if d.NodeIP != nil && s.allSecure(ctx, *d.NodeIP, Hosts(d.Deployment, s.SitesDomain)) {
			if err := s.Store.SetSSLStatus(ctx, d.ID, domain.SSLActive); err != nil {
				return err
			}
			s.logger(ctx, d.ID, d.NodeID, domain.ActionHealthCheck)(domain.LevelInfo, "Sertifikat SSL aktif", true)
			s.announce(ctx, d.ID)
		}
	}
	return nil
}

// leavePreviousNode finishes a migration. The new node already serves the
// site, so an unreachable old node only leaves a warning.
func (s *Deployments) leavePreviousNode(ctx context.Context, d domain.Deployment, site orchestrator.Site) {
	log := s.logger(ctx, d.ID, d.PreviousNodeID, domain.ActionMigrate)
	_, target, err := s.target(ctx, *d.PreviousNodeID)
	if err == nil {
		err = s.Executor.Teardown(ctx, target, site, log)
	}
	if err != nil {
		log(domain.LevelWarn, fmt.Sprintf("old node was not cleaned up, remove %s there by hand: %v", fmt.Sprintf("/opt/heycloud/sites/%d", d.ID), err), false)
	}
	ctx = context.WithoutCancel(ctx)
	err = s.Store.InTx(ctx, func(tx *repository.Store) error {
		if err := tx.SetDeploymentNodes(ctx, d.ID, d.NodeID, nil); err != nil {
			return err
		}
		return tx.ReleaseSlot(ctx, *d.PreviousNodeID)
	})
	if err != nil {
		slog.Error("cannot finish migration", "deployment_id", d.ID, "error", err)
		return
	}
	log(domain.LevelInfo, "migration finished", false)
}

func (s *Deployments) act(parent context.Context, j job) {
	ctx, cancel := context.WithTimeout(parent, actionTimeout)
	defer cancel()
	d, err := s.Store.DeploymentByID(ctx, j.id)
	if err != nil {
		slog.Error("cannot load deployment", "deployment_id", j.id, "error", err)
		return
	}
	// The state may have changed while the job waited.
	if d.NodeID == nil {
		return
	}
	if j.unpaid {
		wanted, err := s.unpaidActionStands(ctx, d, j.action)
		if err != nil {
			slog.Error("cannot check the renewal", "deployment_id", j.id, "error", err)
		}
		if err != nil || !wanted {
			return
		}
	} else if j.miningCase != 0 {
		if !runs(d) {
			return
		}
	} else if d.Status != requiredStatus[j.action] {
		return
	}
	if err := s.runAction(ctx, d, j); err != nil {
		s.settleFailure(parent, j, d.NodeID, err)
		if j.unpaid && j.action == domain.ActionUnsuspend && clientCause(err) {
			// Trying again cannot help. As failed, the client can repair it.
			if err := s.Store.Resume(context.WithoutCancel(ctx), d.ID, domain.StatusFailed); err != nil {
				slog.Error("cannot save deployment status", "deployment_id", d.ID, "error", err)
			}
		}
	}
}

// runs reports whether the client's containers are up. After a failed
// deployment the previous version still is.
func runs(d domain.Deployment) bool {
	return d.Status == domain.StatusActive || d.Status == domain.StatusFailed && d.DeployedAt != nil
}

// unpaidActionStands checks again, because the client may have paid while the
// job waited.
func (s *Deployments) unpaidActionStands(ctx context.Context, d domain.Deployment, action string) (bool, error) {
	cutOff, err := s.Store.IsCutOff(ctx, d.ID)
	if action == domain.ActionSuspend {
		return cutOff && runs(d), err
	}
	return !cutOff && d.Status == domain.StatusSuspended && d.SuspendedUnpaid, err
}

func (s *Deployments) runAction(ctx context.Context, d domain.Deployment, j job) error {
	action := j.action
	pkg, err := s.Store.PackageByID(ctx, d.PackageID)
	if err != nil {
		return err
	}
	site, err := s.site(ctx, d, pkg)
	if err != nil {
		return err
	}
	_, target, err := s.target(ctx, *d.NodeID)
	if err != nil {
		return err
	}
	log := s.logger(ctx, d.ID, d.NodeID, action)
	log(domain.LevelInfo, action+" started", false)
	switch action {
	case domain.ActionRestart:
		if err := s.Executor.Restart(ctx, target, site, log); err != nil {
			return err
		}
		log(domain.LevelInfo, noun(d)+" dimulai ulang", true)
	case domain.ActionSuspend:
		if err := s.Executor.Suspend(ctx, target, site, log); err != nil {
			return err
		}
		if err := s.saveSuspension(ctx, d, j); err != nil {
			return err
		}
		message := "Layanan ditangguhkan"
		if j.miningCase != 0 {
			message = "Layanan ditangguhkan karena terdeteksi menambang kripto, yang dilarang di Hey Cloud. Hubungi kami lewat tiket bantuan."
		}
		if j.unpaid {
			message = "Layanan ditangguhkan karena perpanjangannya belum dibayar. Data tetap tersimpan."
		}
		log(domain.LevelWarn, message, true)
	case domain.ActionUnsuspend:
		if err := s.Executor.Unsuspend(ctx, target, site, log); err != nil {
			return err
		}
		if err := s.Store.Resume(ctx, d.ID, domain.StatusActive); err != nil {
			return err
		}
		if err := s.updateRelay(ctx, d, site, log); err != nil {
			log(domain.LevelWarn, err.Error(), false)
		}
		log(domain.LevelInfo, "Layanan aktif kembali", true)
		// Its database may have been made read-only before it was suspended.
		s.recheckDatabases()
		s.deployChanges(ctx, d.ID)
	}
	return nil
}

func (s *Deployments) saveSuspension(ctx context.Context, d domain.Deployment, j job) error {
	return s.Store.InTx(ctx, func(tx *repository.Store) error {
		if err := tx.Suspend(ctx, d.ID, d.Status, j.unpaid, j.miningCase != 0); err != nil || j.miningCase == 0 {
			return err
		}
		if _, err := tx.ResolveMiningCase(ctx, j.miningCase, domain.MiningSuspended, j.decidedBy); err != nil {
			return err
		}
		return s.Mail.suspendedForMining(ctx, tx, d)
	})
}

func (s *Deployments) target(ctx context.Context, nodeID int64) (domain.Node, orchestrator.Target, error) {
	n, err := s.Store.NodeByID(ctx, nodeID)
	if err != nil {
		return n, orchestrator.Target{}, err
	}
	t, err := s.Nodes.Target(ctx, n)
	return n, t, err
}

func (s *Deployments) site(ctx context.Context, d domain.Deployment, pkg domain.Package) (orchestrator.Site, error) {
	u, err := s.Store.UserByID(ctx, d.UserID)
	if err != nil {
		return orchestrator.Site{}, err
	}
	env, err := s.Env(d)
	vars := make([]orchestrator.EnvVar, len(env))
	for i, v := range env {
		vars[i] = orchestrator.EnvVar{Key: v.Key, Value: v.Value}
	}
	if err != nil {
		return orchestrator.Site{}, err
	}
	relayFrom, err := s.Store.RelayIP(ctx, d.ID)
	return orchestrator.Site{RelayFrom: relayFrom, DeploymentID: d.ID, Name: d.SiteName, Hosts: Hosts(d, s.SitesDomain), Template: d.TemplateType,
		RepoOrImage: d.RepoOrImage, Port: d.ContainerPort, WhatsApp: u.Phone, RAMMB: pkg.Features.RAMMB, CPU: pkg.Features.CPU, Env: vars}, err
}

func noun(d domain.Deployment) string {
	if d.IsApp() {
		return "Aplikasi"
	}
	if d.IsDatabase() {
		return "Database"
	}
	return "Website"
}

// Hosts lists the hostnames to serve, the preferred one first. Asking for a
// certificate before DNS is right would make Caddy wait longer and longer
// between attempts, so a custom domain only counts once it is connected.
func Hosts(d domain.Deployment, sitesDomain string) []string {
	hosts := []string{}
	if d.CustomDomain != nil && d.DomainState == domain.DomainConnected {
		hosts = append(hosts, *d.CustomDomain)
		if d.DomainWWW {
			hosts = append(hosts, "www."+*d.CustomDomain)
		}
	}
	if d.Subdomain != nil {
		hosts = append(hosts, *d.Subdomain+"."+sitesDomain)
	}
	return hosts
}
