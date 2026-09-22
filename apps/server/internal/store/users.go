package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

var (
	ErrNotFound    = errors.New("store: not found")
	ErrExists      = errors.New("store: already exists")
	ErrNotAMember  = errors.New("store: user is not a member")
	ErrAlreadyOpen = errors.New("store: connection already in transaction")
)

type User struct {
	ID           string
	Username     string
	DisplayName  string
	Bio          string
	Phone        string
	Email        string
	HasPhone     bool
	HasEmail     bool
	AvatarFileID string
	Privacy      []byte
	CreatedAt    time.Time
}

func scanUser(row pgx.Row) (*User, error) {
	var u User
	var phone, email, avatar *string
	err := row.Scan(&u.ID, &u.Username, &u.DisplayName, &u.Bio,
		&phone, &email, &avatar, &u.Privacy, &u.CreatedAt)
	if err != nil {
		return nil, err
	}
	if phone != nil {
		u.Phone, u.HasPhone = *phone, true
	}
	if email != nil {
		u.Email, u.HasEmail = *email, true
	}
	if avatar != nil {
		u.AvatarFileID = *avatar
	}
	return &u, nil
}

const userColumns = `u.id::text, u.username::text, u.display_name, u.bio,
	u.phone::text, u.email::text, u.avatar_file_id::text, u.privacy, u.created_at`

// userColumnsPlain is the same column list without the alias, for INSERT
// RETURNING where PostgreSQL rejects table-qualified names.
const userColumnsPlain = `id::text, username::text, display_name, bio,
	phone::text, email::text, avatar_file_id::text, privacy, created_at`

func (db *DB) getUser(ctx context.Context, where string, args ...any) (*User, error) {
	row := db.Pool.QueryRow(ctx, `select `+userColumns+` from users u `+where, args...)
	return scanUser(row)
}

func (db *DB) GetUserByID(ctx context.Context, id string) (*User, error) {
	u, err := db.getUser(ctx, `where u.id = $1::uuid`, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return u, err
}

func (db *DB) GetUserByPrincipal(ctx context.Context, kind, value string) (*User, error) {
	if kind != "phone" && kind != "email" {
		return nil, fmt.Errorf("store: unknown principal kind %q", kind)
	}
	col := kind
	u, err := db.getUser(ctx, `where u.`+col+` = $1`, value)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return u, err
}

func (db *DB) UsernameAvailable(ctx context.Context, username string) bool {
	var n int
	err := db.Pool.QueryRow(ctx,
		`select count(*) from users where username = $1`, username).Scan(&n)
	return err == nil && n == 0
}

func (db *DB) CreateUser(ctx context.Context, username, displayName, email, phone string) (*User, error) {
	var emailArg, phoneArg any
	if email != "" {
		emailArg = email
	}
	if phone != "" {
		phoneArg = phone
	}
	rows, err := db.Pool.Query(ctx, `
		insert into users (username, display_name, email, phone)
		values ($1, $2, $3, $4)
		on conflict do nothing
		returning `+userColumnsPlain,
		username, displayName, emailArg, phoneArg)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if rows.Next() {
		return scanUser(rows)
	}
	return nil, ErrExists
}

// EnsureUserByPrincipal returns the user bound to the principal, creating one
// on first login (auto-registration) with a collision-free username derived
// from the email local-part.
func (db *DB) EnsureUserByPrincipal(ctx context.Context, kind, value, displayName string) (*User, error) {
	u, err := db.GetUserByPrincipal(ctx, kind, value)
	if err == nil {
		return u, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return nil, err
	}

	base := suggestUsername(value)
	username := base
	for i := 2; !db.UsernameAvailable(ctx, username); i++ {
		username = fmt.Sprintf("%s%d", base, i)
	}

	email, phone := "", ""
	if kind == "email" {
		email = value
	} else {
		phone = value
	}
	return db.CreateUser(ctx, username, displayName, email, phone)
}

// suggestUsername derives a username from an email address or phone.
func suggestUsername(principal string) string {
	local := principal
	if i := strings.Index(local, "@"); i > 0 {
		local = local[:i]
	}
	var b strings.Builder
	for _, r := range strings.ToLower(local) {
		if r == '.' || r == '_' || r == '-' || (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "user"
	}
	return b.String()
}

func (db *DB) UpdateUserProfile(ctx context.Context, id, displayName, bio string) (*User, error) {
	row := db.Pool.QueryRow(ctx, `
		update users set display_name = $2, bio = $3
		where id = $1::uuid
		returning `+userColumnsPlain, id, displayName, bio)
	return scanUser(row)
}

// SetUserAvatar points the user's avatar at a files row, or clears it when
// avatarFileID is nil. The caller validates existence/ownership/kind.
func (db *DB) SetUserAvatar(ctx context.Context, id string, avatarFileID *string) (*User, error) {
	row := db.Pool.QueryRow(ctx, `
		update users set avatar_file_id = $2::uuid
		where id = $1::uuid
		returning `+userColumnsPlain, id, avatarFileID)
	return scanUser(row)
}

// ListContacts returns every distinct user sharing a direct 1:1 conversation
// with me, ordered by display name (see migration 0004).
func (db *DB) ListContacts(ctx context.Context, id string) ([]*User, error) {
	rows, err := db.Pool.Query(ctx, `select * from list_contacts($1::uuid)`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// UpdateUserPrivacy sets a single key in the users.privacy jsonb document,
// preserving any other keys.
func (db *DB) UpdateUserPrivacy(ctx context.Context, id, key, value string) error {
	_, err := db.Pool.Exec(ctx, `
		update users set privacy = jsonb_set(privacy, $2::text[], to_jsonb($3::text), true)
		where id = $1::uuid`, id, "{"+key+"}", value)
	return err
}

// HasDirectChat reports whether the two users share a direct 1:1
// conversation; it backs the "contacts" last-seen privacy tier.
func (db *DB) HasDirectChat(ctx context.Context, a, b string) (bool, error) {
	var ok bool
	err := db.Pool.QueryRow(ctx, `
		select exists(
			select 1
			from conversation_members ma
			join conversation_members mb on mb.conversation_id = ma.conversation_id
			join conversations cv on cv.id = ma.conversation_id
			where cv.kind = 'direct'
			  and ma.user_id = $1::uuid
			  and mb.user_id = $2::uuid
		)`, a, b).Scan(&ok)
	return ok, err
}

func (db *DB) SetUsername(ctx context.Context, id, username string) error {
	_, err := db.Pool.Exec(ctx, `update users set username = $2 where id = $1::uuid`, id, username)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return ErrExists
	}
	return err
}

type UserSearchResult struct {
	ID          string
	Username    string
	DisplayName string
	Bio         string
	AvatarID    string
}

func (db *DB) SearchUsers(ctx context.Context, q string, limit int) ([]UserSearchResult, error) {
	if limit <= 0 || limit > 50 {
		limit = 20
	}
	if q == "" {
		return nil, nil
	}
	rows, err := db.Pool.Query(ctx, `
		select u.id::text, u.username::text, u.display_name, u.bio, u.avatar_file_id::text
		from users u
		where u.username ilike $1 or u.display_name ilike $1
		order by (u.username = lower($2)) desc, u.display_name
		limit $3`,
		"%"+q+"%", q, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]UserSearchResult, 0)
	for rows.Next() {
		var r UserSearchResult
		var avatar *string
		if err := rows.Scan(&r.ID, &r.Username, &r.DisplayName, &r.Bio, &avatar); err != nil {
			return nil, err
		}
		if avatar != nil {
			r.AvatarID = *avatar
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
