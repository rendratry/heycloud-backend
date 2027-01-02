package service

import (
	"context"
	"log/slog"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/rendratry/heycloud-backend/internal/domain"
	"github.com/rendratry/heycloud-backend/internal/orchestrator"
	"github.com/rendratry/heycloud-backend/internal/projectzip"
	"github.com/rendratry/heycloud-backend/internal/repository"
)

// foundFolders are kept when an image has them. They are the usual places for
// uploads, and never hold code.
var foundFolders = []string{"?storage/app", "?public/uploads", "?uploads", "?media", "?static/uploads", "?assets/uploads", "?writable/uploads", "?wp-content/uploads"}

// kindFolders are where each tech stack saves uploads by habit. Clients rarely
// send these folders along, because they are empty in the project.
var kindFolders = map[string][]string{
	projectzip.KindLaravel:     {"+storage/app"},
	projectzip.KindSymfony:     {"+public/uploads"},
	projectzip.KindCodeIgniter: {"+uploads"},
	projectzip.KindPHP:         {"+uploads"},
	projectzip.KindDjango:      {"+media"},
	projectzip.KindFlask:       {"+uploads", "+instance"},
	projectzip.KindFastAPI:     {"+uploads"},
	projectzip.KindPython:      {"+uploads"},
	projectzip.KindNext:        {"+uploads", "+public/uploads"},
	projectzip.KindNuxt:        {"+uploads", "+public/uploads"},
	projectzip.KindSvelteKit:   {"+uploads"},
	projectzip.KindNest:        {"+uploads", "+public/uploads"},
	projectzip.KindNode:        {"+uploads", "+public/uploads"},
	projectzip.KindGo:          {"+uploads"},
	projectzip.KindJava:        {"+uploads"},
	projectzip.KindDotnet:      {"+uploads", "+wwwroot/uploads"},
	projectzip.KindDocker:      {},
}

// keptFolders lists the folders that outlive a deployment. kind is empty for
// images and Git repositories. Finished frontends only have what was built.
func keptFolders(kind string, own []string) []string {
	folders := []string{}
	if usual, runsCode := kindFolders[kind]; runsCode || kind == "" {
		folders = append(append(append(folders, "+"+domain.StorageDir), usual...), foundFolders...)
	}
	for _, f := range own {
		folders = append(folders, "+"+f)
	}
	return folders
}

const maxOwnFolders = 10

var (
	folderPattern = regexp.MustCompile(`^/?[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)*$`)
	// systemFolders cannot be kept, and neither can the folders below them.
	systemFolders = []string{"bin", "boot", "dev", "etc", "lib", "lib64", "proc", "run", "sbin", "sys", "tmp", "usr/bin", "usr/lib", "usr/sbin", "var/run"}
	// parentFolders hold the application itself or most of the system.
	parentFolders = []string{"app", "home", "opt", "root", "srv", "usr", "usr/share", "usr/src", "usr/src/app", "usr/share/nginx", "usr/share/nginx/html", "var", "var/www", "var/www/html"}
)

// cleanFolders checks the folders a client wants to keep.
func cleanFolders(in []string) (domain.StringList, error) {
	out := domain.StringList{}
	for _, f := range in {
		if f = strings.TrimSpace(f); f == "" {
			continue
		}
		if len(f) > 1 {
			f = strings.TrimSuffix(strings.TrimPrefix(f, "./"), "/")
		}
		refuse := func(why string) error {
			return domain.E(domain.KindInvalid, "invalid_folder", "the folder %q cannot be kept: %s", f, why)
		}
		if len(f) > 150 || !folderPattern.MatchString(f) || path.Clean(f) != f || strings.HasPrefix(f, "..") {
			return nil, refuse("use a path such as public/images or /var/lib/app, with letters, digits, dots, dashes and underscores")
		}
		if rest, absolute := strings.CutPrefix(f, "/"); absolute {
			system := slices.ContainsFunc(systemFolders, func(s string) bool { return rest == s || strings.HasPrefix(rest, s+"/") })
			if system || slices.Contains(parentFolders, rest) {
				return nil, refuse("it holds the application or the system")
			}
		}
		if !slices.Contains(out, f) {
			out = append(out, f)
		}
	}
	if len(out) > maxOwnFolders {
		return nil, domain.E(domain.KindInvalid, "invalid_folder", "at most %d folders can be added", maxOwnFolders)
	}
	return out, nil
}

// attachFiles adds the kept folders to the site, and where to copy the files
// from when they are on another node.
func (s *Deployments) attachFiles(ctx context.Context, d domain.Deployment, pkg domain.Package, site *orchestrator.Site) error {
	if !d.IsApp() || d.StorageMB(pkg.Features) < 1 && d.FilesNodeID == nil {
		return nil
	}
	kind := ""
	if d.UploadID != nil {
		upload, err := s.Store.UploadByID(ctx, *d.UploadID)
		if err != nil {
			return err
		}
		kind = upload.Kind
	}
	folders := keptFolders(kind, d.StorageFolders)
	if len(folders) == 0 && d.FilesNodeID == nil {
		return nil
	}
	site.Files = &orchestrator.Files{LimitMB: filesLimitMB(d, pkg.Features), Folders: folders}
	if d.FilesNodeID != nil && *d.FilesNodeID != *d.NodeID {
		_, from, err := s.target(ctx, *d.FilesNodeID)
		if err != nil {
			return err
		}
		site.MoveFilesFrom = &from
	}
	return nil
}

// filesLimitMB is 1 GB for files from before a package lost its storage.
func filesLimitMB(d domain.Deployment, f domain.PackageFeatures) int {
	if limit := d.StorageMB(f); limit > 0 {
		return limit
	}
	return 1024
}

// RecheckFiles asks for CheckFiles now, because limits may have changed.
func (s *Deployments) RecheckFiles() { recheck(s.filesDue) }

// CheckFiles measures the files of every running backend, and gives the nodes
// the limits that changed. The limit itself is a property of the file system.
func (s *Deployments) CheckFiles(ctx context.Context) error {
	rows, err := s.Store.RunningFiles(ctx)
	if err != nil {
		return err
	}
	byNode := map[int64][]repository.FilesRow{}
	for _, r := range rows {
		byNode[*r.FilesNodeID] = append(byNode[*r.FilesNodeID], r)
	}
	for nodeID, list := range byNode {
		if err := s.checkNodeFiles(ctx, nodeID, list); err != nil && ctx.Err() == nil {
			slog.Error("cannot measure files", "node_id", nodeID, "error", err)
		}
	}
	return ctx.Err()
}

// nearlyFull leaves time to react, and allows for what the file system needs.
func nearlyFull(usedMB, limitMB int) bool { return usedMB*100 >= limitMB*95 }

func (s *Deployments) checkNodeFiles(ctx context.Context, nodeID int64, list []repository.FilesRow) error {
	ctx, cancel := context.WithTimeout(ctx, actionTimeout)
	defer cancel()
	_, target, err := s.target(ctx, nodeID)
	if err != nil {
		return err
	}
	ids := make([]int64, len(list))
	for i, r := range list {
		ids[i] = r.ID
	}
	usage, err := s.Executor.CheckFiles(ctx, target, ids)
	if err != nil {
		return err
	}
	for _, u := range usage {
		i := slices.Index(ids, u.DeploymentID)
		if i < 0 {
			continue
		}
		if err := s.Store.SaveFilesUsage(ctx, u.DeploymentID, u.UsedMB, u.Folders); err != nil {
			return err
		}
		limit := filesLimitMB(list[i].Deployment, list[i].Features)
		if list[i].FilesLimitMB != limit || u.UsedMB > limit {
			if err := s.limitFiles(ctx, target, list[i], u.UsedMB, limit); err != nil {
				slog.Error("cannot change the storage limit", "deployment_id", u.DeploymentID, "error", err)
			}
		}
		if nearlyFull(u.UsedMB, limit) && !nearlyFull(list[i].FilesUsedMB, limit) {
			s.logger(ctx, u.DeploymentID, &nodeID, domain.ActionHealthCheck)(domain.LevelWarn,
				"Penyimpanan berkas hampir penuh. Setelah penuh, aplikasi tidak bisa menyimpan berkas baru.", true)
		}
	}
	return nil
}

// limitFiles changes the limit while the application runs. A busy deployment
// sets it by itself, or gets it at the next check.
func (s *Deployments) limitFiles(ctx context.Context, target orchestrator.Target, r repository.FilesRow, usedMB, limitMB int) error {
	value, _ := s.locks.LoadOrStore(r.ID, &sync.Mutex{})
	mu := value.(*sync.Mutex)
	if !mu.TryLock() {
		return nil
	}
	defer mu.Unlock()
	// It may have moved or stopped while this waited.
	d, err := s.Store.DeploymentByID(ctx, r.ID)
	if err != nil || d.Status != domain.StatusActive || d.FilesNodeID == nil || *d.FilesNodeID != target.NodeID {
		return err
	}
	// Another check that started at the same time may have set it already.
	if d.FilesLimitMB == limitMB && usedMB <= limitMB {
		return nil
	}
	if err := s.Executor.LimitFiles(ctx, target, r.ID, limitMB); err != nil {
		return err
	}
	if usedMB > limitMB {
		// The rest is taken back once files are deleted, so check again.
		limitMB = 0
	}
	return s.Store.SetFilesLimit(ctx, r.ID, limitMB)
}

// measureFiles shows the kept folders right after a deployment.
func (s *Deployments) measureFiles(ctx context.Context, d domain.Deployment, pkg domain.Package) {
	d.FilesLimitMB = filesLimitMB(d, pkg.Features) // just deployed with it
	list := []repository.FilesRow{{Deployment: d, Features: pkg.Features}}
	if err := s.checkNodeFiles(ctx, *d.NodeID, list); err != nil && ctx.Err() == nil {
		slog.Error("cannot measure files", "deployment_id", d.ID, "error", err)
	}
}
