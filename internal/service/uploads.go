package service

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/rendratry/heycloud-backend/internal/domain"
	"github.com/rendratry/heycloud-backend/internal/projectzip"
	"github.com/rendratry/heycloud-backend/internal/repository"
)

const (
	// maxUnusedUploads per client. A newer upload replaces the oldest.
	maxUnusedUploads = 5
	unusedUploadTTL  = 24 * time.Hour
	uploadSweep      = 30 * time.Minute
	checkTimeout     = 5 * time.Minute
	parallelChecks   = 2
)

// Uploads checks and keeps the projects that clients send as a ZIP.
type Uploads struct {
	Store *repository.Store
	Dir   string
	// Scanner is nil without a virus scanner, which only development accepts.
	Scanner projectzip.Scanner
	Enabled bool

	checks chan struct{}
}

// Prepare must run before anything else.
func (u *Uploads) Prepare() error {
	u.checks = make(chan struct{}, parallelChecks)
	if !u.Enabled {
		return nil
	}
	if err := os.MkdirAll(u.Dir, 0o700); err != nil {
		return fmt.Errorf("UPLOAD_DIR: %w", err)
	}
	return nil
}

// Run removes unused uploads until ctx is cancelled.
func (u *Uploads) Run(ctx context.Context) {
	if u.Enabled {
		every(ctx, uploadSweep, u.Sweep)
	}
}

func cleanFileName(name string) string {
	name = strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) && r != '/' && r != '\\' {
			return r
		}
		return -1
	}, strings.ToValidUTF8(name, ""))
	if name = strings.TrimSpace(name); name == "" {
		return "project.zip"
	}
	if r := []rune(name); len(r) > 200 {
		name = string(r[:200])
	}
	return name
}

// Save checks a ZIP and keeps the project only when nothing is wrong with it.
func (u *Uploads) Save(ctx context.Context, userID int64, name string, body io.Reader) (domain.AppUpload, error) {
	upload := domain.AppUpload{UserID: userID, FileName: cleanFileName(name), StorageName: rand.Text()}
	if !u.Enabled {
		return upload, domain.E(domain.KindUnavailable, "uploads_unavailable", "ZIP uploads need a virus scanner: set CLAMAV_ADDR")
	}
	source, err := os.CreateTemp(u.Dir, "incoming-")
	if err != nil {
		return upload, err
	}
	defer os.Remove(source.Name())
	defer source.Close()
	if _, err := io.Copy(source, body); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return upload, domain.E(domain.KindInvalid, "upload_too_large", "the ZIP is larger than %d MB", projectzip.MaxUpload>>20)
		}
		return upload, domain.E(domain.KindInvalid, "upload_interrupted", "the upload stopped before the end")
	}

	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	select {
	case u.checks <- struct{}{}:
		defer func() { <-u.checks }()
	case <-ctx.Done():
		return upload, domain.E(domain.KindUnavailable, "queue_full", "too many uploads are being checked, try again shortly")
	}
	if err := u.check(ctx, source, &upload); err != nil {
		var rejected *projectzip.Rejected
		if errors.As(err, &rejected) {
			slog.Warn("upload refused", "user_id", userID, "problems", rejected.Problems)
			return upload, err
		}
		slog.Error("cannot check an upload", "user_id", userID, "error", err)
		return upload, domain.E(domain.KindUnavailable, "check_failed", "the ZIP could not be checked, so it was not accepted")
	}
	if err := u.Store.CreateUpload(ctx, &upload); err != nil {
		os.Remove(u.path(upload)) //nolint:errcheck // Sweep finds it again
		return upload, err
	}
	unused, err := u.Store.UnusedUploadsOf(ctx, userID)
	if err != nil {
		return upload, err
	}
	return upload, u.removeAll(ctx, unused[min(len(unused), maxUnusedUploads):])
}

func (u *Uploads) removeAll(ctx context.Context, uploads []domain.AppUpload) error {
	for _, upload := range uploads {
		if err := u.remove(ctx, upload); err != nil {
			return err
		}
	}
	return nil
}

// RemoveUnused deletes the client's uploads that no service uses.
func (u *Uploads) RemoveUnused(ctx context.Context, userID int64) error {
	unused, err := u.Store.UnusedUploadsOf(ctx, userID)
	if err != nil {
		return err
	}
	return u.removeAll(ctx, unused)
}

func (u *Uploads) path(upload domain.AppUpload) string {
	return filepath.Join(u.Dir, upload.StorageName)
}

func (u *Uploads) check(ctx context.Context, source *os.File, upload *domain.AppUpload) (err error) {
	target, err := os.OpenFile(u.path(*upload), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		if err = errors.Join(err, target.Close()); err != nil {
			os.Remove(target.Name()) //nolint:errcheck
		}
	}()
	hash := sha256.New()
	result, err := projectzip.Check(ctx, source, u.Scanner, io.MultiWriter(target, hash))
	if err != nil {
		return err
	}
	upload.Kind, upload.NeedsServer, upload.FileCount, upload.UnpackedBytes, upload.Skipped = result.Kind, result.NeedsServer, result.Files, result.UnpackedSize, result.Skipped
	if upload.Skipped == nil {
		upload.Skipped = domain.StringList{}
	}
	upload.SHA256 = hex.EncodeToString(hash.Sum(nil))
	return nil
}

// Own returns the client's upload.
func (u *Uploads) Own(ctx context.Context, userID, id int64) (domain.AppUpload, error) {
	upload, err := u.Store.UploadByID(ctx, id)
	if errors.Is(err, sql.ErrNoRows) || err == nil && upload.UserID != userID {
		return upload, domain.E(domain.KindConflict, "upload_missing", "this upload does not exist any more, send the ZIP again")
	}
	return upload, err
}

// Open returns the checked project, unless the file changed since the check.
func (u *Uploads) Open(ctx context.Context, id int64) (io.ReadCloser, error) {
	upload, err := u.Store.UploadByID(ctx, id)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(u.path(upload))
	if err != nil {
		return nil, fmt.Errorf("the uploaded project is missing: %w", err)
	}
	hash := sha256.New()
	if _, err = io.Copy(hash, f); err == nil {
		_, err = f.Seek(0, io.SeekStart)
	}
	if err == nil && hex.EncodeToString(hash.Sum(nil)) != upload.SHA256 {
		err = errors.New("the uploaded project changed after its check")
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func (u *Uploads) remove(ctx context.Context, upload domain.AppUpload) error {
	// The row goes first: the database refuses while a service uses it.
	if err := u.Store.DeleteUpload(ctx, upload.ID); err != nil {
		if repository.IsReferenced(err) {
			return nil
		}
		return err
	}
	if err := os.Remove(u.path(upload)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// Sweep deletes uploads that were never used or have been replaced, and files
// that an interrupted upload left behind.
func (u *Uploads) Sweep(ctx context.Context) error {
	if err := u.Store.ReleaseCancelledUploads(ctx); err != nil {
		return err
	}
	unused, err := u.Store.UnusedUploads(ctx, time.Now().Add(-unusedUploadTTL).UnixMilli())
	if err != nil {
		return err
	}
	if err := u.removeAll(ctx, unused); err != nil {
		return err
	}
	files, err := os.ReadDir(u.Dir)
	if err != nil {
		return err
	}
	names, err := u.Store.UploadNames(ctx)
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
		if err := os.Remove(filepath.Join(u.Dir, f.Name())); err != nil {
			return err
		}
	}
	return nil
}
