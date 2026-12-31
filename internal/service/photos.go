package service

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/rendratry/heycloud-backend/internal/domain"
	"github.com/rendratry/heycloud-backend/internal/orchestrator"
	"github.com/rendratry/heycloud-backend/internal/photo"
	"github.com/rendratry/heycloud-backend/internal/repository"
	"github.com/rendratry/heycloud-backend/internal/sitepage"
)

const (
	// unusedPhotoTTL leaves time to fill in the page and save it.
	unusedPhotoTTL = 24 * time.Hour
	// replacedPhotoTTL protects photos that are being added in another window.
	replacedPhotoTTL = time.Hour
	photoSweep       = time.Hour
	// unpaidPhotoBytes keeps orders that nobody pays from filling the disk.
	unpaidPhotoBytes = 20 << 20
	parallelPhotos   = 2
)

// Photos keeps the pictures of landing pages. Each deployment copies those that
// the page shows to its node, so a lost node loses none.
type Photos struct {
	Store *repository.Store
	Dir   string

	drawing chan struct{}
}

// Prepare must run before anything else.
func (p *Photos) Prepare() error {
	p.drawing = make(chan struct{}, parallelPhotos)
	if err := os.MkdirAll(p.Dir, 0o700); err != nil {
		return fmt.Errorf("UPLOAD_DIR: %w", err)
	}
	return nil
}

// Run removes unused photos until ctx is cancelled.
func (p *Photos) Run(ctx context.Context) { every(ctx, photoSweep, p.Sweep) }

func (p *Photos) path(name string) string { return filepath.Join(p.Dir, name) }

func (p *Photos) draw(ctx context.Context, raw []byte) ([]byte, string, error) {
	select {
	case p.drawing <- struct{}{}:
		defer func() { <-p.drawing }()
	case <-ctx.Done():
		return nil, "", ctx.Err()
	}
	out, extension, err := photo.Encode(raw)
	if errors.Is(err, photo.ErrTooLarge) {
		return nil, "", domain.E(domain.KindInvalid, "photo_too_large", "the photo has too many pixels")
	}
	if err != nil {
		return nil, "", domain.E(domain.KindInvalid, "invalid_photo", "send a JPEG, PNG or WebP image")
	}
	return out, extension, nil
}

// Save stores a photo for a landing page and returns its value for the content.
func (p *Photos) Save(ctx context.Context, d domain.Deployment, pkg domain.PackageFeatures, raw []byte) (string, error) {
	if d.TemplateType != domain.TemplatePage {
		return "", domain.E(domain.KindConflict, "no_content", "this site is not made from a page template")
	}
	if d.Status == domain.StatusCancelled || d.Status == domain.StatusSuspended {
		return "", domain.E(domain.KindConflict, "invalid_state", "a %s deployment takes no photos", d.Status)
	}
	out, extension, err := p.draw(ctx, raw)
	if err != nil {
		return "", err
	}
	name := rand.Text() + "." + extension
	if err := os.WriteFile(p.path(name), out, 0o600); err != nil {
		os.Remove(p.path(name)) //nolint:errcheck // Sweep finds it again
		return "", err
	}
	err = p.Store.InTx(ctx, func(tx *repository.Store) error {
		current, err := tx.LockDeployment(ctx, d.ID)
		if err != nil {
			return err
		}
		stored, err := tx.PhotosOf(ctx, d.ID)
		if err != nil {
			return err
		}
		used, limit := int64(len(out)), int64(current.StorageMB(pkg))<<20
		for _, s := range stored {
			used += s.SizeBytes
		}
		if used > limit {
			return domain.E(domain.KindConflict, "storage_full", "the photos need more than the %d MB of this service", limit>>20)
		}
		if current.Status == domain.StatusPendingPayment && used > unpaidPhotoBytes {
			return domain.E(domain.KindConflict, "photos_after_payment", "more photos can be added once the order is paid")
		}
		return tx.CreatePhoto(ctx, domain.Photo{Name: name, DeploymentID: d.ID, SizeBytes: int64(len(out))})
	})
	if err != nil {
		os.Remove(p.path(name)) //nolint:errcheck
		return "", err
	}
	return sitepage.PhotoPrefix + name, nil
}

// Open returns a photo by its name, which nobody can guess.
func (p *Photos) Open(name string) (*os.File, error) {
	if !sitepage.IsPhotoName(name) {
		return nil, os.ErrNotExist
	}
	return os.Open(p.path(name))
}

// SaveContent stores content whose photos all belong to the site, and drops
// the photos it no longer shows.
func (p *Photos) SaveContent(ctx context.Context, id int64, fields domain.TemplateFields, content domain.Content) error {
	shown := sitepage.Photos(fields, content)
	var dropped []string
	err := p.Store.InTx(ctx, func(tx *repository.Store) error {
		if _, err := tx.LockDeployment(ctx, id); err != nil {
			return err
		}
		stored, err := tx.PhotosOf(ctx, id)
		if err != nil {
			return err
		}
		for _, name := range shown {
			if !slices.ContainsFunc(stored, func(s domain.Photo) bool { return s.Name == name }) {
				return domain.E(domain.KindConflict, "photo_missing", "%s%s is not a photo of this site any more, upload it again", sitepage.PhotoPrefix, name)
			}
		}
		if err := tx.SaveContent(ctx, id, content); err != nil {
			return err
		}
		dropped = unused(stored, shown, replacedPhotoTTL)
		return tx.DeletePhotos(ctx, dropped)
	})
	if err != nil {
		return err
	}
	return p.remove(dropped)
}

func unused(stored []domain.Photo, shown []string, age time.Duration) (names []string) {
	before := time.Now().Add(-age).UnixMilli()
	for _, s := range stored {
		if s.CreatedAt < before && !slices.Contains(shown, s.Name) {
			names = append(names, s.Name)
		}
	}
	return names
}

func (p *Photos) remove(names []string) error {
	for _, name := range names {
		if err := os.Remove(p.path(name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

// ofSite lists what the node has to serve next to the page.
func (p *Photos) ofSite(t domain.SiteTemplate, d domain.Deployment) []orchestrator.Photo {
	content, _ := sitepage.Clean(t.Fields, d.Content)
	out := []orchestrator.Photo{}
	for _, name := range sitepage.Photos(t.Fields, content) {
		info, err := os.Stat(p.path(name))
		if err != nil {
			// The rest of the page is worth more than one photo.
			slog.Error("a photo is missing", "deployment_id", d.ID, "error", err)
			continue
		}
		out = append(out, orchestrator.Photo{Name: name, Size: info.Size(), Open: func() (io.ReadCloser, error) { return p.Open(name) }})
	}
	return out
}

// Sweep deletes photos that no page shows, those of orders that were never
// paid, and files that an interrupted upload left behind.
func (p *Photos) Sweep(ctx context.Context) error {
	ids, err := p.Store.SitesWithOldPhotos(ctx, time.Now().Add(-unusedPhotoTTL).UnixMilli())
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := p.sweepSite(ctx, id); err != nil {
			return err
		}
	}
	files, err := os.ReadDir(p.Dir)
	if err != nil {
		return err
	}
	names, err := p.Store.PhotoNames(ctx)
	if err != nil {
		return err
	}
	known := map[string]bool{}
	for _, n := range names {
		known[n] = true
	}
	for _, f := range files {
		info, err := f.Info()
		if err != nil || known[f.Name()] || !info.Mode().IsRegular() || time.Since(info.ModTime()) < time.Hour {
			continue
		}
		if err := os.Remove(p.path(f.Name())); err != nil {
			return err
		}
	}
	return nil
}

func (p *Photos) sweepSite(ctx context.Context, id int64) error {
	var dropped []string
	err := p.Store.InTx(ctx, func(tx *repository.Store) error {
		d, err := tx.LockDeployment(ctx, id)
		if err != nil {
			return err
		}
		shown := []string{}
		if d.TemplateID != nil && d.Status != domain.StatusCancelled {
			t, err := tx.SiteTemplateByID(ctx, *d.TemplateID)
			if err != nil {
				return err
			}
			content, _ := sitepage.Clean(t.Fields, d.Content)
			shown = sitepage.Photos(t.Fields, content)
		}
		stored, err := tx.PhotosOf(ctx, id)
		if err != nil {
			return err
		}
		dropped = unused(stored, shown, unusedPhotoTTL)
		return tx.DeletePhotos(ctx, dropped)
	})
	if err != nil {
		return err
	}
	return p.remove(dropped)
}
