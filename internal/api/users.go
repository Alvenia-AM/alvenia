// SPDX-License-Identifier: EUPL-1.2

package api

import (
	"context"

	"github.com/alvenia-am/alvenia/internal/admin"
	"github.com/alvenia-am/alvenia/internal/auth"
)

func (a *API) ListUsers(
	ctx context.Context,
	_ ListUsersRequestObject,
) (ListUsersResponseObject, error) {
	users, err := a.auth.Users(ctx)
	if err != nil {
		return nil, err
	}
	views := make(ListUsers200JSONResponse, len(users))
	for i, u := range users {
		views[i] = newUser(u)
	}
	return views, nil
}

// newUser describes a user account as the contract names it.
func newUser(
	u auth.Principal,
) User {
	return User{Username: u.Username, Admin: u.PlatformAdmin, Disabled: u.Disabled}
}

func (a *API) CreateUser(
	ctx context.Context,
	req CreateUserRequestObject,
) (CreateUserResponseObject, error) {
	isAdmin := req.Body.Admin != nil && *req.Body.Admin
	if err := a.admin.CreateUser(ctx, req.Body.Username, req.Body.Password, isAdmin); err != nil {
		return nil, err
	}
	return CreateUser201JSONResponse{Username: req.Body.Username, Admin: isAdmin}, nil
}

func (a *API) GetUser(
	ctx context.Context,
	req GetUserRequestObject,
) (GetUserResponseObject, error) {
	u, err := a.auth.UserByName(ctx, req.Username)
	if err != nil {
		return nil, err
	}
	return GetUser200JSONResponse(newUser(u)), nil
}

func (a *API) UpdateUser(
	ctx context.Context,
	req UpdateUserRequestObject,
) (UpdateUserResponseObject, error) {
	u, err := a.admin.UpdateUser(ctx, principal(ctx), req.Username, admin.UserChange{Admin: req.Body.Admin, Password: req.Body.Password, Disabled: req.Body.Disabled})
	if err != nil {
		return nil, err
	}
	return UpdateUser200JSONResponse(newUser(u)), nil
}

func (a *API) DeleteUser(
	ctx context.Context,
	req DeleteUserRequestObject,
) (DeleteUserResponseObject, error) {
	if err := a.admin.DeleteUser(ctx, req.Username); err != nil {
		return nil, err
	}
	return DeleteUser204Response{}, nil
}

// ListTokens lists the caller's own tokens, never another user's.
func (a *API) ListTokens(
	ctx context.Context,
	_ ListTokensRequestObject,
) (ListTokensResponseObject, error) {
	tokens, err := a.auth.Tokens(ctx, principal(ctx).UserID)
	if err != nil {
		return nil, err
	}
	views := make(ListTokens200JSONResponse, len(tokens))
	for i, t := range tokens {
		views[i] = TokenInfo{Name: t.Name, Organization: t.Organization, CreatedAt: t.CreatedAt, ExpiresAt: t.ExpiresAt}
	}
	return views, nil
}

// RevokeToken revokes one of the caller's own tokens.
func (a *API) RevokeToken(
	ctx context.Context,
	req RevokeTokenRequestObject,
) (RevokeTokenResponseObject, error) {
	if err := a.auth.RevokeToken(ctx, principal(ctx).UserID, req.Token); err != nil {
		return nil, err
	}
	return RevokeToken204Response{}, nil
}

// CreateToken issues a token to the caller, never to another user.
func (a *API) CreateToken(
	ctx context.Context,
	req CreateTokenRequestObject,
) (CreateTokenResponseObject, error) {
	token, err := a.admin.IssueToken(ctx, principal(ctx), req.Body.Organization, req.Body.Name, req.Body.ExpiresAt)
	if err != nil {
		return nil, err
	}
	return CreateToken201JSONResponse{Name: req.Body.Name, Token: token, ExpiresAt: req.Body.ExpiresAt}, nil
}
