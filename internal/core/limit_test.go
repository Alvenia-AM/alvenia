// SPDX-License-Identifier: EUPL-1.2

package core

import (
	"net/http"
	"testing"

	"github.com/alvenia-am/alvenia/internal/meta"
)

// sizedFormat is a format whose uploads default to 5 MiB.
type sizedFormat struct {
	testFormat
}

func (sizedFormat) Name() string {
	return "sized"
}

func (sizedFormat) MaxUpload() int64 {
	return 5 << 20
}

func TestTheUploadLimitIsTheRepositorysElseTheFormatsCappedByTheInstance(t *testing.T) {
	s := NewService(nil, nil, nil, nil, testFormat{}, sizedFormat{})
	for name, c := range map[string]struct {
		repo    meta.Repository
		ceiling int64
		want    int64
	}{
		"a format without default":       {meta.Repository{Format: "test"}, 0, DefaultMaxUpload},
		"a format with its default":      {meta.Repository{Format: "sized"}, 0, 5 << 20},
		"the repository's own limit":     {meta.Repository{Format: "sized", MaxUploadBytes: 7 << 20}, 0, 7 << 20},
		"a default above the ceiling":    {meta.Repository{Format: "test"}, 2 << 20, 2 << 20},
		"an own limit above the ceiling": {meta.Repository{Format: "sized", MaxUploadBytes: 7 << 20}, 6 << 20, 6 << 20},
		"an own limit under the ceiling": {meta.Repository{Format: "sized", MaxUploadBytes: 1 << 20}, 6 << 20, 1 << 20},
	} {
		s.UploadCeiling = c.ceiling
		if got := s.UploadLimit(c.repo); got != c.want {
			t.Errorf("%s: limit %d, want %d", name, got, c.want)
		}
	}
}

func TestOnlyAnUploadPastItsLimitIsTooLarge(t *testing.T) {
	if !TooLarge(&http.MaxBytesError{Limit: 10}) || !TooLarge(ErrTooLarge) {
		t.Error("an upload past its limit is not recognised")
	}
	if TooLarge(ErrBadPath) {
		t.Error("another error is taken for an upload past its limit")
	}
}
