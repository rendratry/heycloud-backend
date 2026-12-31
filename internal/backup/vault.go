// Package backup keeps encrypted copies of client data away from the
// servers they came from.
package backup

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"path"
	"time"

	"filippo.io/age"

	"github.com/rendratry/heycloud-backend/internal/domain"
)

// Storage holds files by key. Put must not leave a partial file under the key
// when r fails. Deleting a missing key is not an error.
type Storage interface {
	Put(ctx context.Context, key string, r io.Reader) error
	Get(ctx context.Context, key string) (io.ReadCloser, error)
	Delete(ctx context.Context, key string) error
}

// Vault encrypts everything before it reaches the storage, so the storage
// provider cannot read client data.
type Vault struct {
	storage    Storage
	passphrase string
	prefix     string
}

// NewVault keeps the files of each environment under a prefix of its own.
func NewVault(storage Storage, masterKey []byte, env string) (*Vault, error) {
	passphrase, err := Passphrase(masterKey)
	return &Vault{storage, passphrase, env}, err
}

// Passphrase opens backup files with the age command line tool.
func Passphrase(masterKey []byte) (string, error) {
	key, err := hkdf.Key(sha256.New, masterKey, nil, "heycloud database backups v1", 32)
	return base64.RawURLEncoding.EncodeToString(key), err
}

// Key returns a new storage key. The name of the folder helps people who only
// have the storage to find a client's files.
func (v *Vault) Key(content, folder string, at time.Time) string {
	kind, extension := "databases", ".gz.age"
	if content == domain.ContentFiles {
		kind, extension = "files", ".tar.gz.age"
	}
	return path.Join(v.prefix, kind, folder, at.UTC().Format("20060102T150405Z")+"-"+rand.Text()[:8]+extension)
}

// Save encrypts and stores what write produces, and returns the stored size.
// An error from write leaves nothing behind.
func (v *Vault) Save(ctx context.Context, key string, write func(context.Context, io.Writer) error) (int64, error) {
	recipient, err := age.NewScryptRecipient(v.passphrase)
	if err != nil {
		return 0, err
	}
	// The passphrase is a random 256-bit key, which needs no slow hashing.
	recipient.SetWorkFactor(10)

	// A failed upload must also stop the export.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	reader, writer := io.Pipe()
	written := make(chan error, 1)
	go func() {
		err := func() error {
			sealed, err := age.Encrypt(writer, recipient)
			if err != nil {
				return err
			}
			if err := write(ctx, sealed); err != nil {
				return err
			}
			return sealed.Close()
		}()
		writer.CloseWithError(err)
		written <- err
	}()
	size := &counter{r: reader}
	putErr := v.storage.Put(ctx, key, size)
	if putErr != nil {
		cancel()
	}
	reader.CloseWithError(errors.New("the upload stopped"))
	writeErr := <-written
	if putErr != nil {
		// When the export failed, the upload only repeats its error.
		if writeErr != nil && errors.Is(putErr, writeErr) {
			return 0, writeErr
		}
		return 0, fmt.Errorf("store the backup: %w", putErr)
	}
	return size.n, writeErr
}

type counter struct {
	r io.Reader
	n int64
}

func (c *counter) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

type opened struct {
	io.Reader
	io.Closer
}

// Open returns the decrypted content. Reading fails on a changed or shortened
// file, but only at the point of the damage, so call Verify before replacing
// data with it.
func (v *Vault) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	identity, err := age.NewScryptIdentity(v.passphrase)
	if err != nil {
		return nil, err
	}
	stored, err := v.storage.Get(ctx, key)
	if err != nil {
		return nil, fmt.Errorf("read the backup: %w", err)
	}
	plain, err := age.Decrypt(stored, identity)
	if err != nil {
		stored.Close()
		return nil, fmt.Errorf("read the backup: %w", err)
	}
	return opened{plain, stored}, nil
}

// Verify reads a gzipped backup to its end.
func (v *Vault) Verify(ctx context.Context, key string) error {
	r, err := v.Open(ctx, key)
	if err != nil {
		return err
	}
	defer r.Close()
	unzipped, err := gzip.NewReader(r)
	if err == nil {
		_, err = io.Copy(io.Discard, unzipped)
	}
	if err != nil {
		return fmt.Errorf("the backup file is damaged: %w", err)
	}
	return nil
}

func (v *Vault) Delete(ctx context.Context, key string) error { return v.storage.Delete(ctx, key) }

// Check writes, reads and deletes a small file, to test the settings.
func (v *Vault) Check(ctx context.Context) error {
	key, content := path.Join(v.prefix, "check-"+rand.Text()), []byte("Hey Cloud storage check")
	_, err := v.Save(ctx, key, func(_ context.Context, w io.Writer) error {
		_, err := w.Write(content)
		return err
	})
	if err != nil {
		return err
	}
	r, err := v.Open(ctx, key)
	if err != nil {
		return err
	}
	defer r.Close()
	got, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	if !bytes.Equal(got, content) {
		return errors.New("the storage returned other content than was written")
	}
	if err := v.Delete(ctx, key); err != nil {
		return fmt.Errorf("delete a file: %w", err)
	}
	return nil
}
