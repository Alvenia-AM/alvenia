// SPDX-License-Identifier: EUPL-1.2

package blob

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

// S3Config locates a bucket on any S3-compatible service (AWS, OVH, Scaleway, MinIO).
type S3Config struct {
	Endpoint  string `json:"endpoint"`
	Region    string `json:"region"`
	Bucket    string `json:"bucket"`
	Prefix    string `json:"prefix"`
	AccessKey string `json:"access_key"`
	SecretKey string `json:"secret_key"`
	Insecure  bool   `json:"insecure"`
	// SpoolDir holds uploads while they are hashed; empty means the system temporary directory.
	SpoolDir string `json:"spool_dir"`
}

// conflictRetries bounds the writes a Put retries after a conflict, its wait doubling from S3Store.conflictWait.
const conflictRetries = 6

// S3Store keeps blobs in an S3 bucket.
type S3Store struct {
	client       *minio.Client
	cfg          S3Config
	conflictWait time.Duration
}

var _ Store = (*S3Store)(nil)

// NewS3Store connects to the bucket of cfg; it does not create it.
func NewS3Store(
	cfg S3Config,
) (*S3Store, error) {
	client, err := minio.New(cfg.Endpoint, &minio.Options{
		Creds:        credentials.NewStaticV4(cfg.AccessKey, cfg.SecretKey, ""),
		Secure:       !cfg.Insecure,
		Region:       cfg.Region,
		BucketLookup: minio.BucketLookupPath,
	})
	if err != nil {
		return nil, fmt.Errorf("s3 client for %s: %w", cfg.Endpoint, err)
	}
	return &S3Store{client: client, cfg: cfg, conflictWait: 100 * time.Millisecond}, nil
}

func (s *S3Store) object(
	d Digest,
) string {
	return s.cfg.Prefix + key(d)
}

// Put spools the upload to learn its digest before naming the object, so an
// object only ever exists under the digest of its complete content.
func (s *S3Store) Put(
	ctx context.Context,
	r io.Reader,
	accept func(Info) error,
) (Info, error) {
	f, info, err := spool(s.cfg.SpoolDir, r, accept)
	if err != nil {
		return Info{}, err
	}
	defer discard(f)
	// A 409 is the service refusing a write while another of the same key runs, one of the same bytes since
	// the key is the digest: S3 says PutObject may then be retried, and the other write may have stored it.
	for attempt := 0; ; attempt++ {
		if _, err := s.Stat(ctx, info.Digest); err == nil {
			return info, nil
		} else if !errors.Is(err, ErrNotFound) {
			return Info{}, err
		}
		_, err = s.client.PutObject(ctx, s.cfg.Bucket, s.object(info.Digest), f, info.Size, minio.PutObjectOptions{
			ContentType: "application/octet-stream",
		})
		if err == nil {
			return info, nil
		}
		if minio.ToErrorResponse(err).StatusCode != http.StatusConflict || attempt == conflictRetries {
			return Info{}, fmt.Errorf("upload blob %s: %w", info.Digest, err)
		}
		select {
		case <-ctx.Done():
			return Info{}, fmt.Errorf("upload blob %s: %w", info.Digest, ctx.Err())
		case <-time.After(s.conflictWait << attempt):
		}
	}
}

func (s *S3Store) Open(
	ctx context.Context,
	d Digest,
) (io.ReadCloser, error) {
	// Stat first: GetObject is lazy and would only report a missing key on the first read.
	if _, err := s.Stat(ctx, d); err != nil {
		return nil, err
	}
	obj, err := s.client.GetObject(ctx, s.cfg.Bucket, s.object(d), minio.GetObjectOptions{})
	if err != nil {
		return nil, fmt.Errorf("open blob %s: %w", d, err)
	}
	return obj, nil
}

func (s *S3Store) Stat(
	ctx context.Context,
	d Digest,
) (Info, error) {
	st, err := s.client.StatObject(ctx, s.cfg.Bucket, s.object(d), minio.StatObjectOptions{})
	if minio.ToErrorResponse(err).StatusCode == http.StatusNotFound {
		return Info{}, fmt.Errorf("blob %s: %w", d, ErrNotFound)
	}
	if err != nil {
		return Info{}, fmt.Errorf("stat blob %s: %w", d, err)
	}
	return Info{Digest: d, Size: st.Size}, nil
}

func (s *S3Store) Delete(
	ctx context.Context,
	d Digest,
) error {
	if err := s.client.RemoveObject(ctx, s.cfg.Bucket, s.object(d), minio.RemoveObjectOptions{}); err != nil {
		return fmt.Errorf("delete blob %s: %w", d, err)
	}
	return nil
}
