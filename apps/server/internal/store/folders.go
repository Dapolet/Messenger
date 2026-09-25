package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// FolderFilter holds the users' selection rules for a chat folder. Chat ids in
// the lists are validated against the user's memberships at write time.
// Semantics at read time (chat_id = a conversation the user belongs to):
//
//	archived chats are never shown in folders
//	an id in ExcludeChatIDs always removes the chat
//	an id in IncludeChatIDs keeps only the chats listed there
//	UnreadOnly keeps only chats with unread messages
type FolderFilter struct {
	IncludeChatIDs []string `json:"include_chat_ids"`
	ExcludeChatIDs []string `json:"exclude_chat_ids"`
	UnreadOnly     bool     `json:"unread_only"`
}

// Folder is a user-owned named chat folder.
type Folder struct {
	ID        string
	UserID    string
	Name      string
	Filter    FolderFilter
	Position  int
	CreatedAt time.Time
	UpdatedAt time.Time
}

// ListFolders returns the user's folders ordered by position (then id, for a
// stable tiebreak).
func (db *DB) ListFolders(ctx context.Context, userID string) ([]Folder, error) {
	rows, err := db.Pool.Query(ctx, `
		select id::text, user_id::text, name, filter, position, created_at, updated_at
		from chat_folders
		where user_id = $1::uuid
		order by position asc, id asc`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]Folder, 0, 8)
	for rows.Next() {
		f, err := scanFolder(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *f)
	}
	return out, rows.Err()
}

// GetFolder loads one of the user's folders.
func (db *DB) GetFolder(ctx context.Context, userID, id string) (*Folder, error) {
	f, err := scanFolder(db.Pool.QueryRow(ctx, `
		select id::text, user_id::text, name, filter, position, created_at, updated_at
		from chat_folders
		where id = $1::uuid and user_id = $2::uuid`, id, userID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return f, err
}

// CreateFolder inserts a folder at the end of the user's folder list.
func (db *DB) CreateFolder(ctx context.Context, userID, name string, filter FolderFilter) (*Folder, error) {
	f, err := scanFolder(db.Pool.QueryRow(ctx, `
		insert into chat_folders (user_id, name, filter, position)
		values ($1::uuid, $2, $3,
			(select coalesce(max(position), -1) + 1 from chat_folders where user_id = $1::uuid))
		returning id::text, user_id::text, name, filter, position, created_at, updated_at`,
		userID, name, filter))
	if err != nil {
		return nil, err
	}
	return f, nil
}

// UpdateFolder renames and/or reshapes a user's folder. The position is left
// untouched here; use ReorderFolders for ordering the tab bar.
func (db *DB) UpdateFolder(ctx context.Context, userID, id, name string, filter FolderFilter) (*Folder, error) {
	f, err := scanFolder(db.Pool.QueryRow(ctx, `
		update chat_folders
		set name = $3, filter = $4, updated_at = now()
		where id = $1::uuid and user_id = $2::uuid
		returning id::text, user_id::text, name, filter, position, created_at, updated_at`,
		id, userID, name, filter))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return f, err
}

// DeleteFolder removes one of the user's folders.
func (db *DB) DeleteFolder(ctx context.Context, userID, id string) error {
	tag, err := db.Pool.Exec(ctx, `
		delete from chat_folders where id = $1::uuid and user_id = $2::uuid`, id, userID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// ReorderFolders rewrites the positions of the user's folders from the given id
// list (index == new position). The caller must have validated that ids is a
// permutation of the user's current folder ids.
func (db *DB) ReorderFolders(ctx context.Context, userID string, ids []string) error {
	return db.WithTx(ctx, func(tx pgx.Tx) error {
		for i, id := range ids {
			tag, err := tx.Exec(ctx, `
				update chat_folders set position = $3
				where id = $1::uuid and user_id = $2::uuid`, id, userID, i)
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 0 {
				return ErrNotFound
			}
		}
		return nil
	})
}

func scanFolder(row pgx.Row) (*Folder, error) {
	f := &Folder{}
	var filter []byte
	if err := row.Scan(&f.ID, &f.UserID, &f.Name, &filter, &f.Position, &f.CreatedAt, &f.UpdatedAt); err != nil {
		return nil, err
	}
	if len(filter) == 0 {
		f.Filter = FolderFilter{}
		return f, nil
	}
	if err := json.Unmarshal(filter, &f.Filter); err != nil {
		return nil, err
	}
	return f, nil
}
