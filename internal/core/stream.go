// SPDX-License-Identifier: EUPL-1.2

package core

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"

	"github.com/alvenia-am/alvenia/internal/meta"
)

// transfer is a download from a remote that clients follow while the proxy stores it.
//
// The download copies what the remote sends into a temporary file while it stores it, atomically as ever, in
// the blob store; each client reads that file from its start as it grows, a client joining late included, and
// waits for more until the download ends. A client reaches the end of the file only once the asset is saved:
// a download that fails, or content the store refuses, ends every client in an error instead, so that none
// takes a truncated file for a whole one. A transfer exists only when a client asked to follow the download
// before it started; one that fails before the remote answered, or that nobody followed, leaves its callers
// with the result of the download, as before.
type transfer struct {
	mu   sync.Mutex
	cond *sync.Cond
	// ready is closed once the remote answered and the file is written, or once the download ended without it.
	ready   chan struct{}
	started bool
	file    *os.File
	// contentType and size are what the remote announced, size -1 when it gave none.
	contentType string
	size        int64
	written     int64
	done        bool
	removed     bool
	// asset and result are what the download gave; err is what the clients following it end with.
	asset  meta.Asset
	result error
	err    error
}

func newTransfer() *transfer {
	t := &transfer{ready: make(chan struct{})}
	t.cond = sync.NewCond(&t.mu)
	return t
}

// transfers are the downloads clients wait to follow, by repository and path.
type transfers struct {
	mu   sync.Mutex
	byID map[string]*transfer
}

// follow returns the transfer of key, created if none, and whether the caller created it.
func (ts *transfers) follow(
	key string,
) (*transfer, bool) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if t, ok := ts.byID[key]; ok {
		return t, false
	}
	t := newTransfer()
	ts.byID[key] = t
	return t, true
}

// claim returns the transfer clients wait on for key, nil when none waits for a download to start.
func (ts *transfers) claim(
	key string,
) *transfer {
	ts.mu.Lock()
	t := ts.byID[key]
	ts.mu.Unlock()
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.started || t.done {
		return nil
	}
	return t
}

func (ts *transfers) forget(
	key string,
	t *transfer,
) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if ts.byID[key] == t {
		delete(ts.byID, key)
	}
}

// start opens the file the remote's answer is copied to, for clients to read from.
func (t *transfer) start(
	contentType string,
	size int64,
) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.started || t.done {
		return errors.New("the transfer is followed by another download")
	}
	f, err := os.CreateTemp("", "alvenia-transfer-*")
	if err != nil {
		return fmt.Errorf("spool a transfer: %w", err)
	}
	t.file, t.contentType, t.size, t.started = f, contentType, size, true
	close(t.ready)
	return nil
}

// Write copies p to the file and wakes the clients. A failure fails the clients, never the download, which the
// tee writing here would otherwise stop: the asset is still stored.
func (t *transfer) Write(
	p []byte,
) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.err != nil {
		return len(p), nil
	}
	n, err := t.file.Write(p)
	t.written += int64(n)
	if err != nil {
		t.err = fmt.Errorf("%w: copy for the clients: %v", ErrRemote, err)
	}
	t.cond.Broadcast()
	return len(p), nil
}

// finish ends the transfer with the asset stored or the failure, and removes its file: the clients reading it
// keep it open until they are done.
func (t *transfer) finish(
	asset meta.Asset,
	err error,
) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.done {
		return
	}
	t.done, t.asset, t.result = true, asset, err
	if t.err == nil {
		t.err = err
	}
	if !t.started {
		close(t.ready)
	}
	if t.file != nil {
		t.removed = true
		_ = t.file.Close()
		_ = os.Remove(t.file.Name())
	}
	t.cond.Broadcast()
}

// reader opens the file for one client. When the download ended without one, or removed it, it returns no
// follower but the asset stored, or the failure: ready is only closed by start or finish.
func (t *transfer) reader() (*follower, meta.Asset, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.started || t.removed {
		return nil, t.asset, t.result
	}
	f, err := os.Open(t.file.Name())
	if err != nil {
		return nil, meta.Asset{}, fmt.Errorf("follow a transfer: %w", err)
	}
	return &follower{t: t, f: f}, meta.Asset{}, nil
}

// follower reads a transfer's file as it grows.
type follower struct {
	t    *transfer
	f    *os.File
	read int64
}

func (r *follower) Read(
	p []byte,
) (int, error) {
	for {
		n, err := r.f.Read(p)
		if n > 0 {
			r.read += int64(n)
			return n, nil
		}
		if err != nil && !errors.Is(err, io.EOF) {
			return 0, err
		}
		t := r.t
		t.mu.Lock()
		for r.read >= t.written && !t.done {
			t.cond.Wait()
		}
		done, failure, written := t.done, t.err, t.written
		t.mu.Unlock()
		if r.read >= written && done {
			if failure != nil {
				return 0, failure
			}
			return 0, io.EOF
		}
	}
}

func (r *follower) Close() error {
	return r.f.Close()
}

// stream fetches path for a client that reads it as it comes: it waits for the remote to answer, then returns
// the transfer to follow, or the asset stored when the download did not stream.
func (s *Service) stream(
	ctx context.Context,
	repo meta.Repository,
	path string,
) (Content, error) {
	key := fmt.Sprintf("%d/%s", repo.ID, path)
	t, created := s.transfers.follow(key)
	if created {
		go func() {
			// Detached, like the download it joins: a client gone does not stop it for the others.
			asset, err := s.fetch(context.WithoutCancel(ctx), repo, path)
			t.finish(asset, err)
			s.transfers.forget(key, t)
		}()
	}
	select {
	case <-t.ready:
	case <-ctx.Done():
		return Content{}, ctx.Err()
	}
	r, asset, err := t.reader()
	if err != nil {
		return Content{}, err
	}
	if r == nil {
		// Ended without a file to follow: the download failed, or ended before the client came.
		return s.open(ctx, repo, asset)
	}
	return Content{Asset: meta.Asset{Path: path, ContentType: t.contentType, Size: t.size}, Body: r, Streamed: true}, nil
}
