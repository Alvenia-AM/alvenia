// SPDX-License-Identifier: EUPL-1.2

package api

import (
	"context"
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
		views[i] = User{Username: u.Username, Admin: u.Admin}
	}
	return views, nil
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

// CreateToken issues a token to the caller, never to another user.
func (a *API) CreateToken(
	ctx context.Context,
	req CreateTokenRequestObject,
) (CreateTokenResponseObject, error) {
	token, err := a.admin.IssueToken(ctx, principal(ctx).UserID, req.Body.Name, req.Body.ExpiresAt)
	if err != nil {
		return nil, err
	}
	return CreateToken201JSONResponse{Name: req.Body.Name, Token: token, ExpiresAt: req.Body.ExpiresAt}, nil
}
