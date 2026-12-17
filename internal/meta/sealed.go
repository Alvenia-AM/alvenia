// SPDX-License-Identifier: EUPL-1.2

package meta

import (
	"context"
	"fmt"
	"strconv"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/alvenia-am/alvenia/internal/seal"
)

// querier is a pool or a transaction.
type querier interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// aad names where a sealed value is stored: its table, its column and its row.
func aad(
	table string,
	column string,
	id int64,
) string {
	return table + "/" + column + "/" + strconv.FormatInt(id, 10)
}

// orgKeyAAD binds the key of an organization to its row, wrapped by a KEK.
func orgKeyAAD(
	orgID int64,
) string {
	return aad(orgsTable, "key", orgID)
}

// userDEKAAD binds the DEK of a user to their row, wrapped by a KEK.
func userDEKAAD(
	userID int64,
) string {
	return rowDEKAAD(usersTable, userID)
}

// rowDEKAAD binds the DEK of a row to it, wrapped by its organization's key or, for a user, by a KEK.
func rowDEKAAD(
	table string,
	id int64,
) string {
	return aad(table, "dek", id)
}

// The tables and columns of sealed values, each named once for sealing, opening and rotating alike.
const (
	orgsTable      = "organizations"
	usersTable     = "users"
	storesTable    = "blob_stores"
	signingTable   = "signing_keys"
	signingColumn  = "key"
	remoteTable    = "remote_credentials"
	remoteColumn   = "credentials"
	orgNameColumn  = "name"
	usernameColumn = "username"
	configColumn   = "config"
)

// nextID reserves the id of a row before it is written, since its sealed values are bound to it.
func nextID(
	ctx context.Context,
	q querier,
	table string,
) (int64, error) {
	var id int64
	if err := q.QueryRow(ctx, `SELECT nextval(pg_get_serial_sequence($1, 'id'))`, table).Scan(&id); err != nil {
		return 0, fmt.Errorf("reserve an id in %s: %w", table, err)
	}
	return id, nil
}

// rowKey is the data key (DEK) of one row, which seals its columns.
type rowKey struct {
	table string
	id    int64
	dek   []byte
}

func newRowKey(
	table string,
	id int64,
) rowKey {
	return rowKey{table: table, id: id, dek: seal.NewKey()}
}

func (r rowKey) seal(
	column string,
	value []byte,
) ([]byte, error) {
	return seal.Seal(r.dek, value, aad(r.table, column, r.id))
}

func (r rowKey) open(
	column string,
	sealed []byte,
) ([]byte, error) {
	value, err := seal.Open(r.dek, sealed, aad(r.table, column, r.id))
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", aad(r.table, column, r.id), err)
	}
	return value, nil
}

// wrapIn seals the DEK under the key of the row's organization.
func (r rowKey) wrapIn(
	orgKey []byte,
) ([]byte, error) {
	return seal.Seal(orgKey, r.dek, rowDEKAAD(r.table, r.id))
}

// openRowKey opens the DEK of a row of an organization.
func openRowKey(
	table string,
	id int64,
	orgKey []byte,
	wrapped []byte,
) (rowKey, error) {
	dek, err := seal.Open(orgKey, wrapped, rowDEKAAD(table, id))
	if err != nil {
		return rowKey{}, fmt.Errorf("open %s: %w", rowDEKAAD(table, id), err)
	}
	return rowKey{table: table, id: id, dek: dek}, nil
}

// orgKeyColumns read, from the organization o, what opens its key.
const orgKeyColumns = `o.kek_id, o.key_wrapped`

// openOrgKey opens the key of the organization orgID, which a KEK wrapped.
func openOrgKey(
	keys *seal.Keyring,
	orgID int64,
	kekID int32,
	wrapped []byte,
) ([]byte, error) {
	key, err := keys.Unwrap(kekID, wrapped, orgKeyAAD(orgID))
	if err != nil {
		return nil, fmt.Errorf("open the key of organization %d: %w", orgID, err)
	}
	return key, nil
}

// sealedOrganization is how an organization's row holds its key and its name.
type sealedOrganization struct {
	kekID      int32
	keyWrapped []byte
	dek        []byte
	name       []byte
}

// sealOrganization creates the key of the organization id, returned with its row, and seals its name under a
// DEK of the row.
func sealOrganization(
	keys *seal.Keyring,
	id int64,
	name string,
) (sealedOrganization, []byte, error) {
	key := seal.NewKey()
	kekID, keyWrapped, err := keys.Wrap(key, orgKeyAAD(id))
	if err != nil {
		return sealedOrganization{}, nil, err
	}
	row := newRowKey(orgsTable, id)
	dek, err := row.wrapIn(key)
	if err != nil {
		return sealedOrganization{}, nil, err
	}
	sealedName, err := row.seal(orgNameColumn, []byte(name))
	if err != nil {
		return sealedOrganization{}, nil, err
	}
	return sealedOrganization{kekID: kekID, keyWrapped: keyWrapped, dek: dek, name: sealedName}, key, nil
}

// openName opens the name of the organization id.
func (s sealedOrganization) openName(
	keys *seal.Keyring,
	id int64,
) (string, error) {
	key, err := openOrgKey(keys, id, s.kekID, s.keyWrapped)
	if err != nil {
		return "", err
	}
	row, err := openRowKey(orgsTable, id, key, s.dek)
	if err != nil {
		return "", err
	}
	name, err := row.open(orgNameColumn, s.name)
	return string(name), err
}

// UserNameColumns read, from the user u, what SealedUserName opens.
const UserNameColumns = `u.id, u.kek_id, u.dek, u.username_sealed`

// SealedUserName is a user's name as their row holds it: sealed under a DEK that a KEK wraps, users belonging
// to no organization.
type SealedUserName struct {
	ID    int64
	kekID int32
	dek   []byte
	name  []byte
}

// Targets are the scan targets of UserNameColumns.
func (s *SealedUserName) Targets() []any {
	return []any{&s.ID, &s.kekID, &s.dek, &s.name}
}

// Open returns the name.
func (s *SealedUserName) Open(
	keys *seal.Keyring,
) (string, error) {
	dek, err := keys.Unwrap(s.kekID, s.dek, userDEKAAD(s.ID))
	if err != nil {
		return "", fmt.Errorf("open the key of user %d: %w", s.ID, err)
	}
	name, err := rowKey{table: usersTable, id: s.ID, dek: dek}.open(usernameColumn, s.name)
	return string(name), err
}

// usernameSpace keeps the blind indexes of user names apart from any other indexed value.
const usernameSpace = "username"

// UsernameIndexes are the blind indexes of a name under every index key: one of them finds the user, whichever
// key indexed them.
func UsernameIndexes(
	keys *seal.Keyring,
	username string,
) [][]byte {
	return keys.Indexes(usernameSpace, username)
}

// NewUserRow is what a new user's row holds about their name.
type NewUserRow struct {
	ID      int64
	kekID   int32
	dek     []byte
	name    []byte
	index   []byte
	indexID int32
	// Taken are the indexes of the name under every index key: a user already holding one has the name.
	Taken [][]byte
}

// UserNameInsertColumns are the columns Values fills, in order.
const UserNameInsertColumns = `id, kek_id, dek, username_sealed, username_index, index_id`

// Values are the values of UserNameInsertColumns.
func (u NewUserRow) Values() []any {
	return []any{u.ID, u.kekID, u.dek, u.name, u.index, u.indexID}
}

// SealNewUser reserves the id of a new user and seals their name.
func SealNewUser(
	ctx context.Context,
	q querier,
	keys *seal.Keyring,
	username string,
) (NewUserRow, error) {
	id, err := nextID(ctx, q, usersTable)
	if err != nil {
		return NewUserRow{}, err
	}
	return sealUser(keys, id, username)
}

func sealUser(
	keys *seal.Keyring,
	id int64,
	username string,
) (NewUserRow, error) {
	row := newRowKey(usersTable, id)
	kekID, dek, err := keys.Wrap(row.dek, userDEKAAD(id))
	if err != nil {
		return NewUserRow{}, err
	}
	name, err := row.seal(usernameColumn, []byte(username))
	if err != nil {
		return NewUserRow{}, err
	}
	// Indexes are ordered by key id: the last is the current key's.
	taken := UsernameIndexes(keys, username)
	return NewUserRow{ID: id, kekID: kekID, dek: dek, name: name, index: taken[len(taken)-1], indexID: keys.CurrentIndex(), Taken: taken}, nil
}

// sealConfig seals the configuration of the blob store id under a new DEK of its row, wrapped in the key of
// its organization.
func sealConfig(
	orgKey []byte,
	id int64,
	config []byte,
) (dek []byte, sealed []byte, err error) {
	row := newRowKey(storesTable, id)
	if dek, err = row.wrapIn(orgKey); err != nil {
		return nil, nil, err
	}
	sealed, err = row.seal(configColumn, config)
	return dek, sealed, err
}
