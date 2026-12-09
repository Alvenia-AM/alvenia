// SPDX-License-Identifier: EUPL-1.2

package blob

import (
	"path/filepath"
	"testing"
)

func TestOpen(t *testing.T) {
	dir := t.TempDir()
	fs, err := Open("file", []byte(`{"path": "`+filepath.ToSlash(dir)+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	if f, ok := fs.(*FileStore); !ok || f.root != dir {
		t.Errorf("Open(file) = %#v", fs)
	}
	s3, err := Open("s3", []byte(`{"endpoint": "s3.example.org", "bucket": "b", "prefix": "p/"}`))
	if err != nil {
		t.Fatal(err)
	}
	if s, ok := s3.(*S3Store); !ok || s.cfg.Bucket != "b" || s.cfg.Prefix != "p/" {
		t.Errorf("Open(s3) = %#v", s3)
	}
	for name, c := range map[string][2]string{
		"unknown type":      {"ftp", `{}`},
		"file without path": {"file", `{}`},
		"s3 without bucket": {"s3", `{"endpoint": "x"}`},
		"invalid file json": {"file", `{`},
		"invalid s3 json":   {"s3", `[]`},
	} {
		// A refused store is a nil Store, not a Store holding a nil pointer.
		if s, err := Open(c[0], []byte(c[1])); err == nil || s != nil {
			t.Errorf("%s = %#v, %v, want a nil store and an error", name, s, err)
		}
	}
}
