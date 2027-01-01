// SPDX-License-Identifier: EUPL-1.2

package xet

import (
	"embed"
	"encoding/binary"
	"errors"
	"strconv"
	"strings"
	"testing"
)

//go:embed testdata
var testdata embed.FS

// The reference files of the specification (https://huggingface.co/datasets/xet-team/xet-spec-reference-files):
// the chunks of Electric_Vehicle_Population_Data_20250917.csv, all in one xorb.
const (
	referenceChunks = "Electric_Vehicle_Population_Data_20250917.csv.chunks"
	// referenceFileHash is also the X-Xet-Hash the Hub serves for the file.
	referenceFileHash  = "118a53328412787fee04011dcf82fdc4acf3a4a1eddec341c910d30a306aaf97"
	referenceXorbHash  = "eea25d6ee393ccae385820daed127b96ef0ea034dfb7cf6da3a950ce334b7632"
	referenceRangeHash = "d81c11b1fc9bc2a25587108c675bbfe65ca2e5d350b0cd92c58329fcc8444178"
	referenceFileSize  = 63527244
)

func mustParseHash(
	t testing.TB,
	s string,
) Hash {
	t.Helper()
	h, err := ParseHash(s)
	if err != nil {
		t.Fatalf("ParseHash(%q): %v", s, err)
	}
	return h
}

func readTestdata(
	t testing.TB,
	name string,
) []byte {
	t.Helper()
	data, err := testdata.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// referenceChunkList reads the "<hash> <size>" lines of the reference chunks.
func referenceChunkList(
	t testing.TB,
) []Chunk {
	t.Helper()
	var chunks []Chunk
	for line := range strings.Lines(string(readTestdata(t, referenceChunks))) {
		hash, size, _ := strings.Cut(strings.TrimSpace(line), " ")
		n, err := strconv.ParseUint(size, 10, 64)
		if err != nil {
			t.Fatalf("chunk line %q: %v", line, err)
		}
		chunks = append(chunks, Chunk{Hash: mustParseHash(t, hash), Size: n})
	}
	if len(chunks) != 796 {
		t.Fatalf("%d reference chunks, want 796", len(chunks))
	}
	return chunks
}

func TestAHashIsWrittenAsItsFourLittleEndianWords(t *testing.T) {
	var h Hash
	for i := range h {
		h[i] = byte(i)
	}
	// The example of https://huggingface.co/docs/xet/api#converting-hashes-to-strings.
	const want = "07060504030201000f0e0d0c0b0a090817161514131211101f1e1d1c1b1a1918"
	if got := h.String(); got != want {
		t.Errorf("String() = %s, want %s", got, want)
	}
	if back, err := ParseHash(want); err != nil || back != h {
		t.Errorf("ParseHash(%s) = %v, %v, want %v", want, back, err, h)
	}
}

func TestParseHashRefusesAllButSixtyFourLowercaseHexDigits(t *testing.T) {
	for _, s := range []string{
		"",
		strings.Repeat("a", 63),
		strings.Repeat("a", 65),
		strings.Repeat("A", 64),
		strings.Repeat("g", 64),
		"0x" + strings.Repeat("a", 62),
	} {
		if _, err := ParseHash(s); !errors.Is(err, ErrMalformed) {
			t.Errorf("ParseHash(%q) = %v, want ErrMalformed", s, err)
		}
	}
}

func TestTheReferenceChunksMakeTheReferenceXorbFileAndRangeHashes(t *testing.T) {
	chunks := referenceChunkList(t)
	if got := XorbHash(chunks).String(); got != referenceXorbHash {
		t.Errorf("XorbHash = %s, want %s", got, referenceXorbHash)
	}
	if got := FileHash(chunks).String(); got != referenceFileHash {
		t.Errorf("FileHash = %s, want %s", got, referenceFileHash)
	}
	hashes := make([]Hash, len(chunks))
	for i, c := range chunks {
		hashes[i] = c.Hash
	}
	if got := VerificationHash(hashes).String(); got != referenceRangeHash {
		t.Errorf("VerificationHash = %s, want %s", got, referenceRangeHash)
	}
}

func TestNoChunkMakesTheZeroXorbAndFileHash(t *testing.T) {
	if XorbHash(nil) != (Hash{}) || FileHash(nil) != (Hash{}) {
		t.Errorf("XorbHash(nil) = %s, FileHash(nil) = %s, want zero hashes", XorbHash(nil), FileHash(nil))
	}
}

func TestAChunkIsEligibleForGlobalDeduplicationWhenItsLastWordIsAMultipleOf1024(t *testing.T) {
	for _, c := range []struct {
		last uint64
		want bool
	}{
		{0, true},
		{1024, true},
		{5 << 10, true},
		{1, false},
		{512, false},
		{1<<63 + 1<<9, false},
	} {
		var h Hash
		// The first three words do not count.
		for i := range 24 {
			h[i] = 0xff
		}
		binary.LittleEndian.PutUint64(h[24:], c.last)
		if got := Eligible(h); got != c.want {
			t.Errorf("Eligible(last word %d) = %v, want %v", c.last, got, c.want)
		}
	}
}
