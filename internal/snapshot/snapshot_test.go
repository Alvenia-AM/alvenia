// SPDX-License-Identifier: EUPL-1.2

package snapshot

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
)

func digest(
	data string,
) string {
	sum := sha256.Sum256([]byte(data))
	return hex.EncodeToString(sum[:])
}

// find is the file of index of the given digest, in any state kept.
func find(
	c *Cache,
	index string,
	data string,
) bool {
	for _, files := range c.Files(index) {
		if _, ok := files[digest(data)]; ok {
			return true
		}
	}
	return false
}

func TestAStateIsComputedOnceAndItsFilesFoundByDigest(t *testing.T) {
	c := New()
	var computed atomic.Int32
	set := func(content string) func() (Set, bool, error) {
		return func() (Set, bool, error) {
			computed.Add(1)
			return Set{"list": []byte(content)}, true, nil
		}
	}
	if got, err := c.Get(t.Context(), "apt/1/bookworm", "a", set("first")); err != nil || string(got["list"]) != "first" {
		t.Fatalf("Get = %q, %v", got["list"], err)
	}
	if _, err := c.Get(t.Context(), "apt/1/bookworm", "a", set("again")); err != nil || computed.Load() != 1 {
		t.Errorf("a kept state was computed again: %v", err)
	}
	// A new state: the file of the former one is still found by its digest, for a client reading it late.
	if _, err := c.Get(t.Context(), "apt/1/bookworm", "b", set("second")); err != nil {
		t.Fatal(err)
	}
	if !find(c, "apt/1/bookworm", "first") || !find(c, "apt/1/bookworm", "second") {
		t.Error("the current or the former state is not kept")
	}
	if find(c, "apt/10/bookworm", "first") {
		t.Error("an index found the files of another")
	}
	// Two states per index: the third drops the first.
	if _, err := c.Get(t.Context(), "apt/1/bookworm", "c", set("third")); err != nil {
		t.Fatal(err)
	}
	if find(c, "apt/1/bookworm", "first") || !find(c, "apt/1/bookworm", "second") {
		t.Error("an index keeps more than its two latest states")
	}
	if _, err := c.Get(t.Context(), "apt/1/bookworm", "d", func() (Set, bool, error) {
		return nil, false, errors.New("down")
	}); err == nil {
		t.Error("an error was not passed on")
	}
	if _, err := c.Get(t.Context(), "apt/1/bookworm", "d", set("fourth")); err != nil {
		t.Errorf("an error was kept: %v", err)
	}
}

func TestTheIndexesComputedLongestAgoGoFirst(t *testing.T) {
	c := New()
	put := func(index string) {
		if _, err := c.Get(t.Context(), index, "s", func() (Set, bool, error) {
			return Set{"list": []byte(index)}, true, nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	for i := range indexes {
		put(fmt.Sprint(i))
	}
	// Index 0 is computed again, in a new state: the one computed longest ago is 1.
	if _, err := c.Get(t.Context(), "0", "t", func() (Set, bool, error) {
		return Set{"list": []byte("0 again")}, true, nil
	}); err != nil {
		t.Fatal(err)
	}
	put("new")
	if !find(c, "0", "0 again") || find(c, "1", "1") || !find(c, "new", "new") {
		t.Error("the index computed longest ago was not the one dropped")
	}
	if len(c.kept) != indexes || len(c.order) != indexes {
		t.Errorf("%d indexes kept, want %d", len(c.kept), indexes)
	}
}

func TestACallerWhoseRequestEndsStopsWaitingAndTheOthersGetTheSet(t *testing.T) {
	c := New()
	release := make(chan struct{})
	started := make(chan struct{})
	slow := func() (Set, bool, error) {
		close(started)
		<-release
		return Set{"list": []byte("computed")}, true, nil
	}
	others := make(chan Set)
	go func() {
		set, _ := c.Get(context.Background(), "apt/1/bookworm", "s", slow)
		others <- set
	}()
	<-started
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := c.Get(ctx, "apt/1/bookworm", "s", slow); !errors.Is(err, context.Canceled) {
		t.Errorf("a cancelled caller waiting = %v, want context.Canceled", err)
	}
	close(release)
	if set := <-others; string(set["list"]) != "computed" {
		t.Errorf("the other caller got %q", set["list"])
	}
}

func TestASetItsComputationSaysIsNotThatStatesIsServedButNotKept(t *testing.T) {
	c := New()
	computed := 0
	compute := func() (Set, bool, error) {
		computed++
		return Set{"list": []byte("later")}, false, nil
	}
	for range 2 {
		if got, err := c.Get(t.Context(), "apt/1/bookworm", "a", compute); err != nil || string(got["list"]) != "later" {
			t.Fatalf("Get = %q, %v", got["list"], err)
		}
	}
	if computed != 2 || find(c, "apt/1/bookworm", "later") {
		t.Errorf("a set not of its state was kept: computed %d times", computed)
	}
}
