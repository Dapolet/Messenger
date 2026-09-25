package folders

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"morse/server/internal/store"
)

var (
	ErrInvalid  = errors.New("folders: invalid input")
	ErrNotFound = errors.New("folders: not found")
)

const (
	maxFolderNameLen = 64
)

type Service struct {
	db *store.DB
}

func New(db *store.DB) *Service {
	return &Service{db: db}
}

// DTO is the wire shape for a folder: its filter plus the chat ids that the
// filter currently selects for the owning user (archived chats excluded),
// ordered like the chat list so the client can render without recomputing.
type DTO struct {
	ID        string             `json:"id"`
	Name      string             `json:"name"`
	Position  int                `json:"position"`
	Filter    store.FolderFilter `json:"filter"`
	ChatIDs   []string           `json:"chat_ids"`
	CreatedAt time.Time          `json:"created_at"`
	UpdatedAt time.Time          `json:"updated_at"`
}

// List returns the user's folders (tab-bar order) with their resolved chat ids.
func (s *Service) List(ctx context.Context, userID string) ([]DTO, error) {
	folders, err := s.db.ListFolders(ctx, userID)
	if err != nil {
		return nil, err
	}
	chats, err := s.db.ListChats(ctx, userID)
	if err != nil {
		return nil, err
	}
	out := make([]DTO, 0, len(folders))
	for _, f := range folders {
		out = append(out, dtoFor(f, chats))
	}
	return out, nil
}

// Get loads a single folder with its resolved chat ids.
func (s *Service) Get(ctx context.Context, userID, id string) (*DTO, error) {
	f, err := s.db.GetFolder(ctx, userID, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	chats, err := s.db.ListChats(ctx, userID)
	if err != nil {
		return nil, err
	}
	dto := dtoFor(*f, chats)
	return &dto, nil
}

// Create makes a new folder with the given filter at the end of the tab bar.
func (s *Service) Create(ctx context.Context, userID, name string, filter store.FolderFilter) (*DTO, error) {
	name, err := s.validate(ctx, userID, name, &filter)
	if err != nil {
		return nil, err
	}
	f, err := s.db.CreateFolder(ctx, userID, name, filter)
	if err != nil {
		return nil, err
	}
	chats, err := s.db.ListChats(ctx, userID)
	if err != nil {
		return nil, err
	}
	dto := dtoFor(*f, chats)
	return &dto, nil
}

// Update renames and/or reshapes a folder. The filter and name are fully
// replaced by the provided values. Position is unchanged; use Reorder.
func (s *Service) Update(ctx context.Context, userID, id, name string, filter store.FolderFilter) (*DTO, error) {
	name, err := s.validate(ctx, userID, name, &filter)
	if err != nil {
		return nil, err
	}
	f, err := s.db.UpdateFolder(ctx, userID, id, name, filter)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	chats, err := s.db.ListChats(ctx, userID)
	if err != nil {
		return nil, err
	}
	dto := dtoFor(*f, chats)
	return &dto, nil
}

// Delete removes a folder.
func (s *Service) Delete(ctx context.Context, userID, id string) error {
	if err := s.db.DeleteFolder(ctx, userID, id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return ErrNotFound
		}
		return err
	}
	return nil
}

// Reorder rewrites the tab-bar order from a list of the user's folder ids.
func (s *Service) Reorder(ctx context.Context, userID string, ids []string) error {
	existing, err := s.db.ListFolders(ctx, userID)
	if err != nil {
		return err
	}
	if len(ids) != len(existing) {
		return fmt.Errorf("%w: must supply exactly the user's folders", ErrInvalid)
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if _, err := uuid.Parse(id); err != nil {
			return fmt.Errorf("%w: invalid folder id", ErrInvalid)
		}
		if seen[id] {
			return fmt.Errorf("%w: duplicate folder id", ErrInvalid)
		}
		seen[id] = true
	}
	for _, f := range existing {
		if !seen[f.ID] {
			return fmt.Errorf("%w: folder list must contain every folder exactly once", ErrInvalid)
		}
	}
	return s.db.ReorderFolders(ctx, userID, ids)
}

// validate normalizes and checks the folder name and filter. Chat ids in the
// filter must be conversations the user belongs to; unknown or foreign ids are
// rejected rather than silently dropped.
func (s *Service) validate(ctx context.Context, userID, name string, filter *store.FolderFilter) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", fmt.Errorf("%w: name is required", ErrInvalid)
	}
	if utf8.RuneCountInString(name) > maxFolderNameLen {
		return "", fmt.Errorf("%w: name too long", ErrInvalid)
	}

	filter.IncludeChatIDs, filter.ExcludeChatIDs = normalizeIDs(filter.IncludeChatIDs), normalizeIDs(filter.ExcludeChatIDs)

	all := make([]string, 0, len(filter.IncludeChatIDs)+len(filter.ExcludeChatIDs))
	all = append(all, filter.IncludeChatIDs...)
	all = append(all, filter.ExcludeChatIDs...)
	if err := s.requireMembership(ctx, userID, all); err != nil {
		return "", err
	}
	return name, nil
}

func normalizeIDs(ids []string) []string {
	seen := make(map[string]bool, len(ids))
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if _, err := uuid.Parse(id); err != nil {
			continue
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}

func (s *Service) requireMembership(ctx context.Context, userID string, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	chats, err := s.db.ListChats(ctx, userID)
	if err != nil {
		return err
	}
	mine := make(map[string]bool, len(chats))
	for _, c := range chats {
		mine[c.ID] = true
	}
	for _, id := range ids {
		if !mine[id] {
			return fmt.Errorf("%w: chat %s is not one of the user's chats", ErrInvalid, id)
		}
	}
	return nil
}

// dtoFor resolves a folder's chat list from the user's conversations
// (prefetched once per request). Filter semantics:
//
//	archived chats never appear in folders
//	an excluded chat is always dropped, even if also included
//	an include list restricts the folder to exactly those chats
//	unread-only keeps only chats with unread messages
func dtoFor(f store.Folder, chats []store.ChatListRow) DTO {
	out := make([]string, 0, len(chats))
	for _, c := range chats {
		if c.IsArchived {
			continue
		}
		if contains(f.Filter.ExcludeChatIDs, c.ID) {
			continue
		}
		if len(f.Filter.IncludeChatIDs) > 0 && !contains(f.Filter.IncludeChatIDs, c.ID) {
			continue
		}
		if f.Filter.UnreadOnly && c.LastSeq <= c.LastReadSeq {
			continue
		}
		out = append(out, c.ID)
	}
	return DTO{
		ID:        f.ID,
		Name:      f.Name,
		Position:  f.Position,
		Filter:    f.Filter,
		ChatIDs:   out,
		CreatedAt: f.CreatedAt,
		UpdatedAt: f.UpdatedAt,
	}
}

func contains(hay []string, needle string) bool {
	for _, s := range hay {
		if s == needle {
			return true
		}
	}
	return false
}
