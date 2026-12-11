// SPDX-License-Identifier: EUPL-1.2

package core

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestASpooledUploadReadsTwiceThenLeavesNoFile(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	s, err := Spool(strings.NewReader("package"))
	if err != nil {
		t.Fatal(err)
	}
	first, _ := io.ReadAll(s)
	if err := s.Rewind(); err != nil {
		t.Fatal(err)
	}
	second, _ := io.ReadAll(s)
	if string(first) != "package" || string(second) != "package" || s.Size != 7 {
		t.Errorf("read %q then %q, size %d; want the upload twice, 7 bytes", first, second, s.Size)
	}
	name := s.Name()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(name); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the spool file is still there after Close: %v", err)
	}
}

type brokenReader struct{}

func (brokenReader) Read(
	[]byte,
) (int, error) {
	return 0, errors.New("connection reset")
}

func TestAnUploadCutShortLeavesNoSpoolFile(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)
	if _, err := Spool(io.MultiReader(strings.NewReader("part"), brokenReader{})); err == nil {
		t.Fatal("Spool of a broken upload reported no error")
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "alvenia-upload-*")); len(left) != 0 {
		t.Errorf("files left behind: %v", left)
	}
	t.Setenv("TMPDIR", filepath.Join(dir, "missing"))
	if _, err := Spool(strings.NewReader("x")); err == nil {
		t.Error("Spool without a temporary folder reported no error")
	}
}
