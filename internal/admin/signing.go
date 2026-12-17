// SPDX-License-Identifier: EUPL-1.2

package admin

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/alvenia-am/alvenia/internal/meta"
	"github.com/alvenia-am/alvenia/internal/signing"
)

// MaxTransitionDays bounds how long a replaced signing key signs on.
const MaxTransitionDays = 365

// SigningKeyChange is a new signing key for a repository: provided, an armored private key, or generated with
// Algorithm. The key it replaces signs on for TransitionDays, a periodic rotation; with none, as after a leak,
// it is dropped at once.
type SigningKeyChange struct {
	Key            string
	Algorithm      string
	TransitionDays int
}

// Groups reports whether the format named format offers groups.
func (a *Admin) Groups(
	format string,
) bool {
	return a.svc.Groups(format)
}

// Signs reports whether repo signs its indexes, so takes a signing key.
func (a *Admin) Signs(
	repo meta.Repository,
) bool {
	return a.svc.Signs(repo)
}

// SigningAlgorithms are the algorithms of the keys format's clients verify, the default first.
func (a *Admin) SigningAlgorithms(
	format string,
) []signing.Algorithm {
	return a.svc.SigningAlgorithms(format)
}

// signsNothing refuses a signing key to a repository that signs nothing.
func signsNothing(
	repo meta.Repository,
) error {
	return Invalid("refusal.signing.signs-nothing", "Type", repo.Type, "Format", repo.Format)
}

// signingKey is the key a repository that signs gets: the one provided, or one generated with algorithm, the
// first of allowed unless given; either of an algorithm the format's clients verify, allowed.
func signingKey(
	repo meta.Repository,
	provided string,
	algorithm string,
	allowed []signing.Algorithm,
) (*signing.Key, error) {
	if provided != "" {
		if algorithm != "" {
			return nil, Invalid("refusal.signing.algorithm-generated-only")
		}
		k, err := signing.Parse(provided)
		if err != nil {
			return nil, Invalid("refusal.signing.key", "Detail", err.Error())
		}
		if !slices.ContainsFunc(allowed, func(a signing.Algorithm) bool {
			return a.Accepts(k)
		}) {
			return nil, notVerified(repo, allowed)
		}
		return k, nil
	}
	if len(allowed) == 0 {
		return nil, notVerified(repo, allowed)
	}
	if algorithm == "" {
		algorithm = string(allowed[0])
	}
	if !slices.Contains(allowed, signing.Algorithm(algorithm)) {
		return nil, notVerified(repo, allowed)
	}
	// A key made before its repository is created knows no organization slug yet.
	k, err := signing.Generate(signing.Algorithm(algorithm), "Alvenia repository "+repo.Name)
	if errors.Is(err, signing.ErrInvalidKey) {
		return nil, Invalid("refusal.signing.key", "Detail", err.Error())
	}
	return k, err
}

// notVerified refuses a key of an algorithm the clients of repo's format do not verify.
func notVerified(
	repo meta.Repository,
	allowed []signing.Algorithm,
) error {
	if len(allowed) == 0 {
		return Invalid("refusal.signing.no-key-verified", "Format", repo.Format)
	}
	names := make([]string, len(allowed))
	for i, a := range allowed {
		names[i] = string(a)
	}
	if len(names) == 1 {
		return Invalid("refusal.signing.algorithm-verified", "Format", repo.Format, "Algorithm", names[0])
	}
	// The word joining the last algorithm is the message's, said in each language.
	last := len(names) - 1
	return Invalid("refusal.signing.algorithms-verified", "Format", repo.Format, "First", strings.Join(names[:last], ", "), "Last", names[last])
}

// setSigningKey stores k as repo's current key, the one it replaces signing on for transition.
func (a *Admin) setSigningKey(
	ctx context.Context,
	repo meta.Repository,
	k *signing.Key,
	transition time.Duration,
) error {
	private, err := k.Private()
	if err != nil {
		return err
	}
	_, err = a.db.SetSigningKey(ctx, repo, k.Fingerprint(), private, transition)
	return err
}

// ReplaceSigningKey gives the repository name of the organization orgID a new signing key.
func (a *Admin) ReplaceSigningKey(
	ctx context.Context,
	orgID int64,
	name string,
	change SigningKeyChange,
) ([]meta.SigningKey, error) {
	if change.TransitionDays < 0 || change.TransitionDays > MaxTransitionDays {
		return nil, Invalid("refusal.signing.transition-range", "Max", MaxTransitionDays)
	}
	repo, err := a.db.RepositoryByName(ctx, orgID, name)
	if err != nil {
		return nil, err
	}
	if !a.Signs(repo) {
		return nil, signsNothing(repo)
	}
	k, err := signingKey(repo, change.Key, change.Algorithm, a.SigningAlgorithms(repo.Format))
	if err != nil {
		return nil, err
	}
	if err := a.setSigningKey(ctx, repo, k, time.Duration(change.TransitionDays)*24*time.Hour); err != nil {
		return nil, err
	}
	return a.db.SigningKeys(ctx, repo)
}

// SigningKeys returns the keys repo signs with, the current one first; none for a repository that signs nothing.
func (a *Admin) SigningKeys(
	ctx context.Context,
	repo meta.Repository,
) ([]meta.SigningKey, error) {
	if !a.Signs(repo) {
		return nil, nil
	}
	return a.db.SigningKeys(ctx, repo)
}
