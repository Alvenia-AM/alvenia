// SPDX-License-Identifier: EUPL-1.2

package auth

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/alvenia-am/alvenia/internal/meta"
)

// Administers reports whether p administers the organization orgID: as an administrator of it or of one above
// it and, for a caller authenticated by a token, only within what the token reaches.
func (s *Service) Administers(
	ctx context.Context,
	p Principal,
	orgID int64,
) (bool, error) {
	if p.UserID == 0 {
		return false, nil
	}
	var ok bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM memberships m JOIN organizations_above($2) up ON up.id = m.organization_id
			WHERE m.user_id = $1 AND m.role = 'admin')
		AND ($3::bigint = 0 OR EXISTS (SELECT 1 FROM organizations_above($2) WHERE id = $3))`, p.UserID, orgID, p.OrganizationID).Scan(&ok)
	if err != nil {
		return false, fmt.Errorf("read whether user %d administers organization %d: %w", p.UserID, orgID, err)
	}
	return ok, nil
}

// ManagesMembers reports whether p may name the members and administrators of the organization orgID: those who
// administer it, and the platform administrator, who names the first administrator of each organization without
// reaching its repositories. A token never carries the platform administrator's right.
func (s *Service) ManagesMembers(
	ctx context.Context,
	p Principal,
	orgID int64,
) (bool, error) {
	if p.PlatformAdmin {
		return true, nil
	}
	return s.Administers(ctx, p, orgID)
}

// OrganizationRole is an organization the caller sees, with what they are in it.
type OrganizationRole struct {
	meta.Organization
	Role meta.Role
}

// Organizations lists by slug the organizations p sees: those they are a member of, and every organization
// below one they administer, which they administer too; a token narrows them to what it reaches.
func (s *Service) Organizations(
	ctx context.Context,
	p Principal,
) ([]OrganizationRole, error) {
	if p.UserID == 0 {
		return nil, nil
	}
	rows, err := s.pool.Query(ctx, `WITH seen AS (
			SELECT organization_id AS id, role FROM memberships WHERE user_id = $1
			UNION SELECT below.id, 'admin' FROM memberships m, organizations_below(m.organization_id) below
				WHERE m.user_id = $1 AND m.role = 'admin'
		)
		SELECT `+meta.OrganizationColumns+`, CASE WHEN bool_or(seen.role = 'admin') THEN 'admin' ELSE 'member' END
		FROM seen JOIN organizations o ON o.id = seen.id
		WHERE $2::bigint = 0 OR o.id IN (SELECT id FROM organizations_below($2))
		GROUP BY o.id ORDER BY o.slug`, p.UserID, p.OrganizationID)
	if err != nil {
		return nil, fmt.Errorf("list organizations of user %d: %w", p.UserID, err)
	}
	orgs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (OrganizationRole, error) {
		var role meta.Role
		o, scanErr := meta.CollectOrganization(s.keys, row, &role)
		return OrganizationRole{Organization: o, Role: role}, scanErr
	})
	if err != nil {
		return nil, fmt.Errorf("read organizations of user %d: %w", p.UserID, err)
	}
	return orgs, nil
}
