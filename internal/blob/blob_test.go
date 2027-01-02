// SPDX-License-Identifier: EUPL-1.2

package blob

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/johannesboyne/gofakes3"
	"github.com/johannesboyne/gofakes3/backend/s3mem"
)

// sha256("hello")
const helloDigest = Digest("2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824")

// failingReader yields some bytes then fails, like a client dropping mid-upload.
type failingReader struct{ sent bool }

func (r *failingReader) Read(
	p []byte,
) (int, error) {
	if r.sent {
		return 0, errors.New("connection reset")
	}
	r.sent = true
	return copy(p, "partial"), nil
}

func newS3Store(
	t *testing.T,
) *S3Store {
	t.Helper()
	return newS3StoreBehind(t, func(bucket http.Handler) http.Handler {
		return bucket
	})
}

// newS3StoreBehind serves the fake bucket through front, which sees each request before the bucket does.
func newS3StoreBehind(
	t *testing.T,
	front func(bucket http.Handler) http.Handler,
) *S3Store {
	t.Helper()
	backend := s3mem.New()
	if err := backend.CreateBucket("blobs"); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(front(gofakes3.New(backend).Server()))
	t.Cleanup(srv.Close)
	s, err := NewS3Store(S3Config{
		Endpoint:  strings.TrimPrefix(srv.URL, "http://"),
		Region:    "us-east-1",
		Bucket:    "blobs",
		Prefix:    "alvenia/",
		AccessKey: "key",
		SecretKey: "secret",
		Insecure:  true,
		SpoolDir:  t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	s.conflictWait = time.Millisecond
	return s
}

func acceptAll(Info) error {
	return nil
}

// forEachStore runs the same contract test on a fresh store of each backend.
func forEachStore(
	t *testing.T,
	test func(t *testing.T, s Store),
) {
	fs, err := NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for name, s := range map[string]Store{"file": fs, "s3": newS3Store(t)} {
		t.Run(name, func(t *testing.T) {
			test(t, s)
		})
	}
}

func read(
	t *testing.T,
	s Store,
	d Digest,
) string {
	t.Helper()
	rc, err := s.Open(context.Background(), d)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := rc.Close(); err != nil {
			t.Error(err)
		}
	}()
	b, err := io.ReadAll(rc)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestStoreNamesABlobByTheSha256OfItsBytes(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		info, err := s.Put(context.Background(), strings.NewReader("hello"), acceptAll)
		if err != nil {
			t.Fatal(err)
		}
		if info != (Info{Digest: helloDigest, Size: 5}) {
			t.Errorf("Put = %+v", info)
		}
		if got := read(t, s, helloDigest); got != "hello" {
			t.Errorf("read %q, want hello", got)
		}
		st, err := s.Stat(context.Background(), helloDigest)
		if err != nil || st.Size != 5 {
			t.Errorf("Stat = %+v, %v", st, err)
		}
	})
}

func TestStoreKeepsTheSameContentAsOneReadableBlob(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		for range 2 {
			if _, err := s.Put(context.Background(), strings.NewReader("hello"), acceptAll); err != nil {
				t.Fatal(err)
			}
		}
		if got := read(t, s, helloDigest); got != "hello" {
			t.Errorf("read %q, want hello", got)
		}
	})
}

func TestStoreReportsAMissingBlobAsErrNotFound(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		missing := Digest(strings.Repeat("0", 64))
		if _, err := s.Stat(ctx, missing); !errors.Is(err, ErrNotFound) {
			t.Errorf("Stat err = %v, want ErrNotFound", err)
		}
		if _, err := s.Open(ctx, missing); !errors.Is(err, ErrNotFound) {
			t.Errorf("Open err = %v, want ErrNotFound", err)
		}
		if err := s.Delete(ctx, missing); err != nil {
			t.Errorf("Delete of a missing blob = %v, want nil", err)
		}
	})
}

func TestStoreDeletesABlob(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		info, err := s.Put(ctx, strings.NewReader("to delete"), acceptAll)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Delete(ctx, info.Digest); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Stat(ctx, info.Digest); !errors.Is(err, ErrNotFound) {
			t.Errorf("Stat after Delete = %v, want ErrNotFound", err)
		}
	})
}

func TestStoreStreamsABlobLargerThanOneBuffer(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		big := bytes.Repeat([]byte("0123456789abcdef"), 1<<16)
		info, err := s.Put(context.Background(), bytes.NewReader(big), acceptAll)
		if err != nil {
			t.Fatal(err)
		}
		if info.Size != int64(len(big)) || read(t, s, info.Digest) != string(big) {
			t.Errorf("1 MiB blob did not round-trip, size %d", info.Size)
		}
	})
}

func TestStoreFailsAnInterruptedUpload(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		if _, err := s.Put(context.Background(), &failingReader{}, acceptAll); err == nil {
			t.Error("Put accepted an interrupted upload")
		}
	})
}

func TestStoreStoresNothingAcceptRefuses(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		refused := errors.New("refused")
		var seen Info
		_, err := s.Put(ctx, strings.NewReader("hello"), func(info Info) error {
			seen = info
			return refused
		})
		if !errors.Is(err, refused) {
			t.Fatalf("Put = %v, want accept's refusal", err)
		}
		if seen != (Info{Digest: helloDigest, Size: 5}) {
			t.Errorf("accept saw %+v, want the digest and size of the content", seen)
		}
		if _, err := s.Stat(ctx, helloDigest); !errors.Is(err, ErrNotFound) {
			t.Errorf("Stat of refused content = %v, want ErrNotFound", err)
		}
	})
}

// filesUnder lists the files left anywhere under root.
func filesUnder(
	t *testing.T,
	root string,
) []string {
	t.Helper()
	var files []string
	err := filepath.WalkDir(root, func(path string, e os.DirEntry, err error) error {
		if err == nil && !e.IsDir() {
			files = append(files, path)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func TestFileStoreLeavesNothingBehindARefusedUpload(t *testing.T) {
	root := t.TempDir()
	s, err := NewFileStore(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(context.Background(), strings.NewReader("hello"), func(Info) error { return errors.New("refused") }); err == nil {
		t.Fatal("Put stored content accept refused")
	}
	if files := filesUnder(t, root); len(files) != 0 {
		t.Errorf("refused upload left %v", files)
	}
}

func TestFileStoreLeavesNothingBehindAnInterruptedUpload(t *testing.T) {
	root := t.TempDir()
	s, err := NewFileStore(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(context.Background(), &failingReader{}, acceptAll); err == nil {
		t.Fatal("Put accepted an interrupted upload")
	}
	if files := filesUnder(t, root); len(files) != 0 {
		t.Errorf("interrupted upload left %v", files)
	}
}

func TestParseDigest(t *testing.T) {
	if d, err := ParseDigest(string(helloDigest)); err != nil || d != helloDigest {
		t.Errorf("ParseDigest(valid) = %q, %v", d, err)
	}
	for _, bad := range []string{"", "abc", strings.ToUpper(string(helloDigest)), string(helloDigest) + "00", "../" + string(helloDigest)[3:]} {
		if _, err := ParseDigest(bad); err == nil {
			t.Errorf("ParseDigest(%q) accepted", bad)
		}
	}
}
