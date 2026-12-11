// SPDX-License-Identifier: EUPL-1.2

package lfs

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// batchRequest is what git-lfs asks of a batch: to download or upload objects, by one of its transfers.
type batchRequest struct {
	Operation string        `json:"operation"`
	Transfers []string      `json:"transfers"`
	Objects   []batchObject `json:"objects"`
}

type batchObject struct {
	OID     string            `json:"oid"`
	Size    int64             `json:"size"`
	Actions map[string]action `json:"actions,omitempty"`
	Error   *objectError      `json:"error,omitempty"`
}

// valid reports whether the object is named by a SHA-256 and sized.
func (o batchObject) valid() bool {
	return validOID.MatchString(o.OID) && o.Size >= 0
}

// action is where git-lfs moves an object, with the header it sends there.
type action struct {
	Href   string            `json:"href"`
	Header map[string]string `json:"header,omitempty"`
}

type objectError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type batchResponse struct {
	Transfer string        `json:"transfer"`
	Objects  []batchObject `json:"objects"`
}

// lfsError is the body of a refused batch, the message git-lfs shows.
type lfsError struct {
	Message string `json:"message"`
}

// batch answers where each object of the request goes: its download link when a repository holds it, its
// upload link when the hosted repository lacks it.
func batch(
	w http.ResponseWriter,
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
) {
	var req batchRequest
	err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBatch)).Decode(&req)
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &tooLarge):
		writeJSON(w, http.StatusRequestEntityTooLarge, lfsError{Message: fmt.Sprintf("a batch is at most %d MiB", maxBatch>>20)})
		return
	case err != nil:
		writeJSON(w, http.StatusBadRequest, lfsError{Message: "invalid batch request: " + err.Error()})
		return
	}
	if len(req.Transfers) > 0 && !slices.Contains(req.Transfers, "basic") {
		writeJSON(w, http.StatusUnprocessableEntity, lfsError{Message: "only the basic transfer is served"})
		return
	}
	// Where the objects are looked for: every repository repo stands for to download, repo itself to upload.
	var where []meta.Repository
	switch req.Operation {
	case "download":
		leaves, err := svc.Leaves(r.Context(), repo)
		if err != nil {
			svc.WriteError(w, r, err)
			return
		}
		where = leaves
	case "upload":
		if err := svc.Authorize(r, repo, true); err != nil {
			svc.WriteError(w, r, err)
			return
		}
		if repo.Type != meta.Hosted {
			writeJSON(w, http.StatusForbidden, lfsError{Message: "only a hosted repository receives objects"})
			return
		}
		where = []meta.Repository{repo}
	default:
		writeJSON(w, http.StatusUnprocessableEntity, lfsError{Message: "unknown operation " + req.Operation})
		return
	}
	paths := make([]string, 0, len(req.Objects))
	for _, o := range req.Objects {
		if o.valid() {
			paths = append(paths, objectPath(o.OID))
		}
	}
	held, err := svc.Held(r.Context(), where, paths)
	if err != nil {
		svc.WriteError(w, r, err)
		return
	}
	href := core.BaseURL(r) + core.Address(repo.Organization, repo.Name) + objectsURL
	// git-lfs sends to an action's link the header the action names: the credentials of the batch.
	var header map[string]string
	if auth := r.Header.Get("Authorization"); auth != "" {
		header = map[string]string{"Authorization": auth}
	}
	out := batchResponse{Transfer: "basic", Objects: make([]batchObject, 0, len(req.Objects))}
	for _, o := range req.Objects {
		answer := batchObject{OID: o.OID, Size: o.Size}
		if !o.valid() {
			answer.Error = &objectError{Code: http.StatusUnprocessableEntity, Message: "invalid object"}
			out.Objects = append(out.Objects, answer)
			continue
		}
		found := held[objectPath(o.OID)]
		switch {
		case req.Operation == "download" && found:
			answer.Actions = map[string]action{"download": {Href: href + o.OID, Header: header}}
		case req.Operation == "download":
			answer.Error = &objectError{Code: http.StatusNotFound, Message: "object not found"}
		case !found:
			answer.Actions = map[string]action{"upload": {Href: href + o.OID, Header: header}}
		}
		out.Objects = append(out.Objects, answer)
	}
	writeJSON(w, http.StatusOK, out)
}
