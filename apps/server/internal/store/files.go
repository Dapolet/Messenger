package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// FileKind mirrors the files.kind check constraint.
const (
	FileKindPhoto = "photo"
	FileKindFile  = "file"
	FileKindThumb = "thumb"
	FileKindAudio = "audio"
	FileKindVideo = "video"
)

// FileRow mirrors one row of the files table.
type FileRow struct {
	ID         string
	OwnerID    string
	Kind       string
	Name       string
	MIME       string
	Size       int64
	SHA256     string
	Width      *int32
	Height     *int32
	StorageKey string
	// ThumbnailOf is the self-uploaded preview id for a photo (nil otherwise).
	// The preview row itself is kind 'thumb' and never sent as message media.
	ThumbnailOf *string
	CreatedAt   time.Time
}

// CreateFile inserts a file row with the caller-supplied id and a storage key
// derived from owner and id (owner/id). The object itself must already be in
// S3 by the time this returns; callers delete the object on insert failure.
func (db *DB) CreateFile(ctx context.Context, f *FileRow) (*FileRow, error) {
	if f.StorageKey == "" {
		f.StorageKey = f.OwnerID + "/" + f.ID
	}
	row, err := scanFileRow(db.Pool.QueryRow(ctx, `
		insert into files (id, owner_id, kind, name, mime, size, sha256, width, height, storage_key, thumbnail_of)
		values ($1::uuid, $2::uuid, $3, $4, $5, $6, $7, $8, $9, $10, $11::uuid)
		returning `+fileColumns, f.ID, f.OwnerID, f.Kind, f.Name, f.MIME, f.Size,
		f.SHA256, f.Width, f.Height, f.StorageKey, f.ThumbnailOf))
	if err != nil {
		return nil, err
	}
	return row, nil
}

// FileByID loads a file row by its public id.
func (db *DB) FileByID(ctx context.Context, id string) (*FileRow, error) {
	f, err := scanFileRow(db.Pool.QueryRow(ctx, `
		select `+fileColumns+`
		from files where id = $1::uuid`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return f, err
}

// FileOwnedBy asserts the file exists and belongs to the given user. Used to
// gate message sends referencing a not-yet-shared attachment.
func (db *DB) FileOwnedBy(ctx context.Context, id, userID string) (*FileRow, error) {
	f, err := scanFileRow(db.Pool.QueryRow(ctx, `
		select `+fileColumns+`
		from files where id = $1::uuid and owner_id = $2::uuid`, id, userID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return f, err
}

// FileAccessible reports whether requester may download the file (owner, or a
// participant of a conversation that already references it).
func (db *DB) FileAccessible(ctx context.Context, id, requester string) (bool, error) {
	var ok bool
	err := db.Pool.QueryRow(ctx, `
		select file_accessible($1::uuid, $2::uuid)`, id, requester).Scan(&ok)
	return ok, err
}

const fileColumns = `id::text, owner_id::text, kind, name, mime, size, sha256, width, height, storage_key, thumbnail_of::text, created_at`

func scanFileRow(row pgx.Row) (*FileRow, error) {
	var f FileRow
	err := row.Scan(&f.ID, &f.OwnerID, &f.Kind, &f.Name, &f.MIME, &f.Size,
		&f.SHA256, &f.Width, &f.Height, &f.StorageKey, &f.ThumbnailOf, &f.CreatedAt)
	if err != nil {
		return nil, err
	}
	return &f, nil
}

// LinkThumbnail points a photo row at its self-uploaded preview. Callers must
// validate ownership and kinds before calling; the row is updated in place.
func (db *DB) LinkThumbnail(ctx context.Context, parentID, thumbID string) (*FileRow, error) {
	f, err := scanFileRow(db.Pool.QueryRow(ctx, `
		update files set thumbnail_of = $2::uuid
		where id = $1::uuid
		returning `+fileColumns, parentID, thumbID))
	if err != nil {
		return nil, err
	}
	return f, nil
}
