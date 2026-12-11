// SPDX-License-Identifier: EUPL-1.2

// Package snapshot keeps the files a format computes for an index, by the state of the database they come from.
// A client reads the index, then the files it lists by digest in requests of their own: a package arriving in
// between would change those files, so the former state's are kept beside the current one. A large index is also
// computed once per change rather than once per request.
package snapshot

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"sync"

	"golang.org/x/sync/singleflight"
)

const (
	// states is how many states of an index are kept: the current one and the one a client may still read.
	states = 2
	// indexes is how many indexes are kept, those computed longest ago dropped first.
	indexes = 64
)

// Set is the files of one state of an index, by name. A set and its files are shared by every caller: none
// may change them.
type Set map[string][]byte

// kept is a state of an index: its files by name and by digest.
type kept struct {
	state    string
	set      Set
	byDigest map[string][]byte
}

// Cache keeps the latest states of the indexes computed.
type Cache struct {
	mu sync.RWMutex
	// kept holds each index's states, the newest last; order its indexes, the one computed longest ago first.
	kept    map[string][]kept
	order   []string
	compute singleflight.Group
}

// New returns an empty cache.
func New() *Cache {
	return &Cache{kept: map[string][]kept{}}
}

// Get returns the set of index in state, computing it through singleflight when it is not kept, and keeping it
// when compute says it is that state's; an error is not kept. A caller whose ctx ends stops waiting, the
// computation going on for the others.
func (c *Cache) Get(
	ctx context.Context,
	index string,
	state string,
	compute func() (Set, bool, error),
) (Set, error) {
	if set, ok := c.lookup(index, state); ok {
		return set, nil
	}
	done := c.compute.DoChan(index+"\x00"+state, func() (any, error) {
		// A caller that waited for the lock may find the state kept by the one before it.
		if set, ok := c.lookup(index, state); ok {
			return set, nil
		}
		set, keep, err := compute()
		if err != nil {
			return nil, err
		}
		if keep {
			c.keep(index, state, set)
		}
		return set, nil
	})
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case result := <-done:
		if result.Err != nil {
			return nil, result.Err
		}
		return result.Val.(Set), nil
	}
}

// lookup returns the set of index in state, when kept.
func (c *Cache) lookup(
	index string,
	state string,
) (Set, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	for _, k := range c.kept[index] {
		if k.state == state {
			return k.set, true
		}
	}
	return nil, false
}

func (c *Cache) keep(
	index string,
	state string,
	set Set,
) {
	digests := make(map[string][]byte, len(set))
	for _, data := range set {
		sum := sha256.Sum256(data)
		digests[hex.EncodeToString(sum[:])] = data
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.kept[index] = append(c.kept[index], kept{state: state, set: set, byDigest: digests})
	// Deleted rather than resliced, so the array holds the dropped state no more.
	if n := len(c.kept[index]); n > states {
		c.kept[index] = slices.Delete(c.kept[index], 0, n-states)
	}
	for i, name := range c.order {
		if name == index {
			c.order = append(c.order[:i], c.order[i+1:]...)
			break
		}
	}
	c.order = append(c.order, index)
	if len(c.order) > indexes {
		delete(c.kept, c.order[0])
		c.order = c.order[1:]
	}
}

// Named returns the file called name in the newest state of index still kept that holds one.
func (c *Cache) Named(
	index string,
	name string,
) ([]byte, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	for _, k := range slices.Backward(c.kept[index]) {
		if data, ok := k.set[name]; ok {
			return data, true
		}
	}
	return nil, false
}

// Files returns the files of each state of index still kept, by their SHA-256 in hex, in the order they were
// computed: a slow computation of a former state may come after the current one, which only keeps both.
func (c *Cache) Files(
	index string,
) []map[string][]byte {
	c.mu.RLock()
	defer c.mu.RUnlock()
	files := make([]map[string][]byte, len(c.kept[index]))
	for i, k := range c.kept[index] {
		files[i] = k.byDigest
	}
	return files
}
