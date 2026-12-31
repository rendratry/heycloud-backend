package backup

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

// partSize is held in memory for each upload. S3 allows 10,000 parts, so one
// file can have 156 GB.
const partSize = 16 << 20

type S3Config struct {
	Endpoint, Region, Bucket, AccessKeyID, SecretAccessKey string
}

// S3 works with every provider that speaks the S3 protocol.
type S3 struct {
	client *minio.Client
	bucket string
}

func NewS3(c S3Config) (*S3, error) {
	u, err := url.Parse(c.Endpoint)
	if err != nil {
		return nil, err
	}
	client, err := minio.New(u.Host, &minio.Options{Secure: u.Scheme == "https", Region: c.Region,
		Creds: credentials.NewStaticV4(c.AccessKeyID, c.SecretAccessKey, "")})
	return &S3{client, c.Bucket}, err
}

// Put relies on S3 multipart uploads, which only appear once they are complete.
func (s *S3) Put(ctx context.Context, key string, r io.Reader) error {
	_, err := s.client.PutObject(ctx, s.bucket, key, r, -1, minio.PutObjectOptions{ContentType: "application/octet-stream",
		// Not every provider knows the newer checksum headers.
		PartSize: partSize, SendContentMd5: true})
	return err
}

func (s *S3) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	return s.client.GetObject(ctx, s.bucket, key, minio.GetObjectOptions{})
}

func (s *S3) Delete(ctx context.Context, key string) error {
	// An upload that a crash interrupted is not a file yet, but takes space.
	// Some keys may not list uploads, so a failure here does not count.
	s.client.RemoveIncompleteUpload(ctx, s.bucket, key) //nolint:errcheck
	return s.client.RemoveObject(ctx, s.bucket, key, minio.RemoveObjectOptions{})
}

// Dir keeps files in a local folder. It is for development only.
type Dir string

func (d Dir) Put(_ context.Context, key string, r io.Reader) error {
	name := filepath.Join(string(d), filepath.FromSlash(key))
	if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(name), ".partial-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name()) //nolint:errcheck // gone after the rename
	_, err = io.Copy(f, r)
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), name)
}

func (d Dir) Get(_ context.Context, key string) (io.ReadCloser, error) {
	return os.Open(filepath.Join(string(d), filepath.FromSlash(key)))
}

func (d Dir) Delete(_ context.Context, key string) error {
	err := os.Remove(filepath.Join(string(d), filepath.FromSlash(key)))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}
