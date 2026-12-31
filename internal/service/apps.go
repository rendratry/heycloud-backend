package service

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/rendratry/heycloud-backend/internal/domain"
	"github.com/rendratry/heycloud-backend/internal/orchestrator"
	"github.com/rendratry/heycloud-backend/internal/repository"
)

// AppSource says where a client's own application or landing page comes from.
type AppSource struct {
	SourceType string `json:"source_type" validate:"required,oneof=docker_app git_app zip_app"`
	// RepoOrImage is the name of the ZIP for zip_app, and ignored as input.
	RepoOrImage   string `json:"repo_or_image" validate:"required_unless=SourceType zip_app,max=300"`
	UploadID      int64  `json:"upload_id,omitempty" validate:"required_if=SourceType zip_app"`
	ContainerPort int    `json:"container_port" validate:"required,gte=1,lte=65535"`
	// GitHub is set for a git_app from the client's GitHub account, and nil for
	// a public repository. RepoOrImage is its address in both cases.
	GitHub *GitHubSource `json:"github"`
}

type GitHubSource struct {
	RepoID int64  `json:"repo_id" validate:"required"`
	Branch string `json:"branch" validate:"required,max=255"`
}

// setRepository puts the repository on the deployment. What stays the same is
// not checked again, so other settings can be saved while GitHub is away.
func (s *Deployments) setRepository(ctx context.Context, d *domain.Deployment, address string, in *GitHubSource) error {
	if in == nil {
		d.GitHubRepoID, d.GitBranch, d.PushedCommit, d.GitCommit, d.GitCommitMessage = nil, "", nil, nil, ""
		return nil
	}
	if d.GitHubRepoID != nil && *d.GitHubRepoID == in.RepoID && d.GitBranch == in.Branch {
		return nil
	}
	next := *d
	next.RepoOrImage, next.GitHubRepoID, next.GitBranch = address, &in.RepoID, in.Branch
	if _, err := s.GitHub.newest(ctx, next); err != nil {
		return unreachable(err)
	}
	d.GitHubRepoID, d.GitBranch, d.PushedCommit, d.GitCommit, d.GitCommitMessage = &in.RepoID, in.Branch, nil, nil, ""
	return nil
}

// ownUpload returns the client's upload, if the service can run it.
func (s *Deployments) ownUpload(ctx context.Context, d domain.Deployment, site bool, id int64) (domain.AppUpload, error) {
	upload, err := s.Uploads.Own(ctx, d.UserID, id)
	if err == nil && site && upload.NeedsServer {
		err = domain.E(domain.KindInvalid, "needs_server", "this project runs a server; order a backend, or export it as static files")
	}
	return upload, err
}

// setSource checks the source and puts it on the client's deployment, which is
// a landing page when site is true.
func (s *Deployments) setSource(ctx context.Context, d *domain.Deployment, site bool, in AppSource) error {
	source := strings.TrimSpace(in.RepoOrImage)
	d.UploadID = nil
	if in.SourceType == domain.TemplateZipApp {
		upload, err := s.ownUpload(ctx, *d, site, in.UploadID)
		if err != nil {
			return err
		}
		d.UploadID, source = &upload.ID, upload.FileName
	}
	if in.SourceType == domain.TemplateDockerApp && !imagePattern.MatchString(source) {
		return domain.E(domain.KindInvalid, "invalid_image", "repo_or_image must be a public Docker image such as nginx:alpine")
	}
	if in.SourceType == domain.TemplateGitApp && !repoPattern.MatchString(source) {
		return domain.E(domain.KindInvalid, "invalid_repo", "repo_or_image must be a public https Git repository URL")
	}
	if domain.NamesMiner(source) {
		return errMining
	}
	if in.SourceType != domain.TemplateGitApp {
		in.GitHub = nil
	}
	if err := s.setRepository(ctx, d, source, in.GitHub); err != nil {
		return err
	}
	d.TemplateType, d.RepoOrImage, d.ContainerPort = in.SourceType, source, in.ContainerPort
	if site {
		d.TemplateType = domain.SiteType(in.SourceType)
	}
	return nil
}

type AppInput struct {
	AppSource
	Env []domain.EnvVar `json:"env" validate:"max=100,dive"`
	// StorageFolders are kept between deployments, next to the automatic ones.
	StorageFolders []string `json:"storage_folders" validate:"max=20"`
}

var errNoSource = domain.E(domain.KindConflict, "not_an_app", "this service does not run code of its own")

var errMining = domain.E(domain.KindInvalid, "mining_not_allowed", "mining cryptocurrency is not allowed")

var envKeyPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func checkEnv(env []domain.EnvVar) error {
	seen := map[string]bool{}
	for _, v := range env {
		if !envKeyPattern.MatchString(v.Key) || v.Key == "PORT" || seen[v.Key] {
			return domain.E(domain.KindInvalid, "invalid_env", "%q is not a usable variable name: use letters, digits and underscores, each name once, and not PORT", v.Key)
		}
		seen[v.Key] = true
		if domain.NamesPool(v.Value) {
			return errMining
		}
		if strings.ContainsFunc(v.Value, func(r rune) bool { return unicode.IsControl(r) && r != '\n' && r != '\t' && r != '\r' }) {
			return domain.E(domain.KindInvalid, "invalid_env", "the value of %q contains control characters", v.Key)
		}
	}
	return nil
}

// Env decrypts the client's environment variables.
func (s *Deployments) Env(d domain.Deployment) ([]domain.EnvVar, error) {
	env := []domain.EnvVar{}
	if d.EncryptedEnv == nil {
		return env, nil
	}
	raw, err := s.Nodes.Cipher.Decrypt(*d.EncryptedEnv)
	if err != nil {
		return env, fmt.Errorf("read the environment variables: %w", err)
	}
	return env, json.Unmarshal([]byte(raw), &env)
}

// SaveApp stores the application's settings and deploys them, unless the
// order is still unpaid.
func (s *Deployments) SaveApp(ctx context.Context, d domain.Deployment, in AppInput) error {
	if d.Source() == "" {
		return errNoSource
	}
	if d.Status != domain.StatusPendingPayment && d.Status != domain.StatusActive && d.Status != domain.StatusFailed {
		return domain.E(domain.KindConflict, "invalid_state", "the settings of a %s deployment cannot be changed", d.Status)
	}
	if d.IsUpdating() {
		return errUpdating
	}
	if err := s.setSource(ctx, &d, d.OwnSite(), in.AppSource); err != nil {
		return err
	}
	if err := checkEnv(in.Env); err != nil {
		return err
	}
	folders, err := cleanFolders(in.StorageFolders)
	if err != nil {
		return err
	}
	if d.OwnSite() && len(folders) > 0 {
		return domain.E(domain.KindInvalid, "invalid_folder", "a landing page keeps no files between deployments")
	}
	d.StorageFolders = folders
	d.EncryptedEnv = nil
	if len(in.Env) > 0 {
		raw, err := json.Marshal(in.Env)
		if err != nil {
			return err
		}
		token, err := s.Nodes.Cipher.Encrypt(string(raw))
		if err != nil {
			return err
		}
		d.EncryptedEnv = &token
	}
	if err := s.Store.SaveApp(ctx, d); err != nil {
		return err
	}
	if d.Status == domain.StatusPendingPayment {
		return nil
	}
	if d.Status == domain.StatusActive {
		return s.queueUpdate(ctx, d.ID, nil)
	}
	return s.Provision(ctx, d.ID)
}

// Redeploy installs the application again from scratch, with a short
// interruption. See Update for the way without one.
func (s *Deployments) Redeploy(ctx context.Context, d domain.Deployment) error {
	if d.Source() == "" {
		return errNoSource
	}
	return s.Provision(ctx, d.ID)
}

// --- Databases -------------------------------------------------------------

func (s *Deployments) newDatabase(packageID int64, engine string) (*domain.ClientDatabase, error) {
	if engine == "" {
		engine = domain.EngineMySQL
	}
	db := &domain.ClientDatabase{PackageID: packageID, Engine: engine, Status: domain.DatabasePendingPayment}
	for _, secret := range []*string{&db.EncryptedPassword, &db.EncryptedRootPassword} {
		// 26 letters and digits, so it is safe in URLs and config files.
		token, err := s.Nodes.Cipher.Encrypt(rand.Text())
		if err != nil {
			return nil, err
		}
		*secret = token
	}
	return db, nil
}

func (s *Deployments) DatabasePassword(db domain.ClientDatabase) (string, error) {
	return s.Nodes.Cipher.Decrypt(db.EncryptedPassword)
}

// attachDatabase adds the backend's paid database to the site, and where to
// copy its data from when that is on another node. It returns nil without one.
func (s *Deployments) attachDatabase(ctx context.Context, d domain.Deployment, site *orchestrator.Site) (*repository.DatabaseRow, error) {
	db, err := s.Store.DatabaseOf(ctx, d.ID)
	if errors.Is(err, sql.ErrNoRows) || err == nil && db.Status == domain.DatabasePendingPayment {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	config := &orchestrator.Database{Engine: db.Engine, LimitMB: db.LimitMB(), RAMMB: db.Features.RAMMB, CPU: db.Features.CPU}
	if config.Password, err = s.DatabasePassword(db.ClientDatabase); err != nil {
		return nil, err
	}
	if config.RootPassword, err = s.Nodes.Cipher.Decrypt(db.EncryptedRootPassword); err != nil {
		return nil, err
	}
	if d.IsDatabase() {
		if config.Public, err = s.publicAccess(db.ClientDatabase); err != nil {
			return nil, err
		}
	}
	site.Database = config
	if db.NodeID != nil && *db.NodeID != *d.NodeID {
		_, from, err := s.target(ctx, *db.NodeID)
		if err != nil {
			return nil, err
		}
		site.MoveDatabaseFrom = &from
	}
	return &db, nil
}

// readOnlyLimit is below the size of any database, also an empty one.
const readOnlyLimit = -1

type databaseCheck struct {
	repository.DatabaseRow
	unpaid bool
}

// recheckDatabases makes a paid database writable without waiting for the next
// interval.
func (s *Deployments) recheckDatabases() { recheck(s.databasesDue) }

func recheck(due chan struct{}) {
	select {
	case due <- struct{}{}:
	default: // One is already waiting.
	}
}

// CheckDatabases measures every running database. SQL servers have
// no storage limit of their own, so a full one becomes read-only until space is freed. One
// whose renewal was missed becomes read-only too: the backend it belongs to may
// be paid for much longer.
func (s *Deployments) CheckDatabases(ctx context.Context) error {
	rows, err := s.Store.RunningDatabases(ctx)
	if err != nil {
		return err
	}
	unpaid, err := s.Store.UnpaidDatabases(ctx)
	if err != nil {
		return err
	}
	byNode := map[int64][]databaseCheck{}
	for _, r := range rows {
		byNode[*r.NodeID] = append(byNode[*r.NodeID], databaseCheck{r, slices.Contains(unpaid, r.ID)})
	}
	for nodeID, list := range byNode {
		if err := s.checkNodeDatabases(ctx, nodeID, list); err != nil && ctx.Err() == nil {
			slog.Error("cannot measure databases", "node_id", nodeID, "error", err)
		}
	}
	return ctx.Err()
}

func (s *Deployments) checkNodeDatabases(ctx context.Context, nodeID int64, list []databaseCheck) error {
	ctx, cancel := context.WithTimeout(ctx, actionTimeout)
	defer cancel()
	_, target, err := s.target(ctx, nodeID)
	if err != nil {
		return err
	}
	byDeployment := map[int64]databaseCheck{}
	limits := make([]orchestrator.DatabaseLimit, len(list))
	for i, r := range list {
		byDeployment[r.DeploymentID] = r
		limits[i] = orchestrator.DatabaseLimit{DeploymentID: r.DeploymentID, LimitMB: r.LimitMB()}
		if r.unpaid {
			limits[i].LimitMB = readOnlyLimit
		}
	}
	usage, err := s.Executor.CheckDatabases(ctx, target, limits)
	if err != nil {
		return err
	}
	for _, u := range usage {
		db, known := byDeployment[u.DeploymentID]
		if !known {
			continue
		}
		if err := s.Store.SaveDatabaseUsage(ctx, db.ID, u.UsedMB, u.OverLimit); err != nil {
			return err
		}
		if u.OverLimit != db.IsOverLimit {
			log := s.logger(ctx, u.DeploymentID, &nodeID, domain.ActionHealthCheck)
			switch {
			case u.OverLimit && db.unpaid:
				log(domain.LevelWarn, "Database hanya bisa dibaca karena perpanjangannya belum dibayar. Data tetap tersimpan.", true)
			case u.OverLimit:
				log(domain.LevelWarn, "Database penuh. Data tetap bisa dibaca dan dihapus, tetapi tidak bisa ditambah.", true)
			default:
				log(domain.LevelInfo, "Database bisa diisi lagi", true)
			}
		}
	}
	return nil
}
