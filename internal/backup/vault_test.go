package backup

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func zipped(t *testing.T, content []byte) func(context.Context, io.Writer) error {
	t.Helper()
	return func(_ context.Context, w io.Writer) error {
		z := gzip.NewWriter(w)
		if _, err := z.Write(content); err != nil {
			return err
		}
		return z.Close()
	}
}

func files(t *testing.T, dir string) (out []string) {
	t.Helper()
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error { //nolint:errcheck
		if err == nil && !d.IsDir() {
			out = append(out, p)
		}
		return err
	})
	return out
}

func TestVault(t *testing.T) {
	dir, key := t.TempDir(), bytes.Repeat([]byte{7}, 32)
	v, err := NewVault(Dir(dir), key, "staging")
	if err != nil {
		t.Fatal(err)
	}
	if err := v.Check(t.Context()); err != nil || len(files(t, dir)) != 0 {
		t.Fatalf("the check must pass and clean up: %v %v", err, files(t, dir))
	}
	name := v.Key("database", "42-toko", time.UnixMilli(1767150000000))
	if !strings.HasPrefix(name, "staging/databases/42-toko/20251231T030000Z-") {
		t.Fatalf("unexpected key %s", name)
	}
	secret := bytes.Repeat([]byte("INSERT INTO pelanggan VALUES ('Budi');\n"), 20_000)
	size, err := v.Save(t.Context(), name, zipped(t, secret))
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, filepath.FromSlash(name))
	raw, _ := os.ReadFile(file)
	if size != int64(len(raw)) || bytes.Contains(raw, []byte{0x1f, 0x8b, 0x08}) {
		t.Fatalf("stored %d bytes, reported %d; the gzip stream must be encrypted", len(raw), size)
	}
	if err := v.Verify(t.Context(), name); err != nil {
		t.Fatal(err)
	}
	r, err := v.Open(t.Context(), name)
	if err != nil {
		t.Fatal(err)
	}
	z, _ := gzip.NewReader(r)
	if got, err := io.ReadAll(z); err != nil || !bytes.Equal(got, secret) {
		t.Fatalf("got %d bytes back: %v", len(got), err)
	}
	r.Close()

	// Another key, a changed byte and a missing end are all noticed.
	other, _ := NewVault(Dir(dir), bytes.Repeat([]byte{8}, 32), "staging")
	if other.Verify(t.Context(), name) == nil {
		t.Error("another master key must not open the file")
	}
	changed := bytes.Clone(raw)
	changed[len(changed)-20] ^= 1
	for what, content := range map[string][]byte{"changed": changed, "shortened": raw[:len(raw)-1], "cut at a chunk": raw[:len(raw)-len(raw)%(64<<10+16)]} {
		if err := os.WriteFile(file, content, 0o600); err != nil {
			t.Fatal(err)
		}
		if v.Verify(t.Context(), name) == nil {
			t.Errorf("a %s file must not pass", what)
		}
	}
}

func TestFailedExportLeavesNothing(t *testing.T) {
	dir := t.TempDir()
	v, _ := NewVault(Dir(dir), bytes.Repeat([]byte{7}, 32), "test")
	broken := errors.New("mysqldump died")
	_, err := v.Save(t.Context(), "a/b", func(_ context.Context, w io.Writer) error {
		w.Write(bytes.Repeat([]byte("x"), 1<<20)) //nolint:errcheck
		return broken
	})
	if !errors.Is(err, broken) || len(files(t, dir)) != 0 {
		t.Fatalf("got %v and files %v", err, files(t, dir))
	}
}

type fullStorage struct{ Dir }

func (fullStorage) Put(_ context.Context, _ string, r io.Reader) error {
	r.Read(make([]byte, 100)) //nolint:errcheck
	return errors.New("quota exceeded")
}

func TestFailedUploadStopsExport(t *testing.T) {
	v, _ := NewVault(fullStorage{}, bytes.Repeat([]byte{7}, 32), "test")
	_, err := v.Save(t.Context(), "a", func(ctx context.Context, w io.Writer) error {
		<-ctx.Done()
		return ctx.Err()
	})
	if err == nil || !strings.Contains(err.Error(), "quota exceeded") {
		t.Fatalf("got %v", err)
	}
}
