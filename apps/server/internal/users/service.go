// Package users exposes profile reads/writes and the wire representation of a
// user. It deliberately owns no transport concerns.
package users

import (
	"context"
	"errors"
	"fmt"

	"bloom/server/internal/audit"
	"bloom/server/internal/rpc"
	"bloom/server/internal/store"
)

type Service struct {
	db *store.DB

	// audit is optional and set after construction, like every other optional
	// collaborator in the tree.
	audit audit.Recorder
}

func New(db *store.DB) *Service { return &Service{db: db} }

// SetAuditor wires the audit recorder in after construction.
func (s *Service) SetAuditor(a audit.Recorder) { s.audit = a }

// ToProto maps a stored user to its protobuf wire form.
func ToProto(u *store.User, self bool) *rpc.User {
	return &rpc.User{
		Id:           u.ID,
		Username:     u.Username,
		DisplayName:  u.DisplayName,
		Bio:          u.Bio,
		IsSelf:       self,
		AvatarFileId: u.AvatarFileID,
	}
}

func (s *Service) Get(ctx context.Context, id string) (*store.User, error) {
	u, err := s.db.GetUserByID(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, ErrNotFound
	}
	return u, err
}

// ListContacts returns the caller's direct-chat peers as rpc.User protos
// (is_self always false; avatars referenced but not resolved).
func (s *Service) ListContacts(ctx context.Context, id string) ([]*rpc.User, error) {
	rows, err := s.db.ListContacts(ctx, id)
	if err != nil {
		return nil, err
	}
	out := make([]*rpc.User, 0, len(rows))
	for _, r := range rows {
		out = append(out, ToProto(r, false))
	}
	return out, nil
}

func (s *Service) Search(ctx context.Context, q string) ([]*rpc.User, error) {
	rows, err := s.db.SearchUsers(ctx, q, 20)
	if err != nil {
		return nil, err
	}
	out := make([]*rpc.User, 0, len(rows))
	for _, r := range rows {
		out = append(out, &rpc.User{
			Id:           r.ID,
			Username:     r.Username,
			DisplayName:  r.DisplayName,
			Bio:          r.Bio,
			AvatarFileId: r.AvatarID,
		})
	}
	return out, nil
}

type UpdateIn struct {
	DisplayName *string
	Username    *string
	Bio         *string
	LastSeen    *string
	// Avatar is a validated files row id; an empty string clears the avatar.
	// Validation of ownership/kind happens in the HTTP layer (the users
	// service has no files dependency).
	Avatar *string
}

// validPrivacyChoice reports whether v is an acceptable privacy value.
func validPrivacyChoice(v string) bool {
	switch v {
	case "everyone", "contacts", "nobody":
		return true
	}
	return false
}

// UpdateProfile applies the provided fields; invalid values are rejected.
func (s *Service) UpdateProfile(ctx context.Context, id string, in UpdateIn) (*rpc.User, error) {
	current, err := s.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	name := current.DisplayName
	bio := current.Bio
	if in.DisplayName != nil {
		name = *in.DisplayName
	}
	if in.Bio != nil {
		bio = *in.Bio
	}
	if bucket(name) == "" {
		return nil, fmt.Errorf("%w: display name is required", ErrInvalid)
	}
	if len(bio) > 512 {
		return nil, fmt.Errorf("%w: bio too long", ErrInvalid)
	}

	u, err := s.db.UpdateUserProfile(ctx, id, name, bio)
	if err != nil {
		return nil, err
	}

	if in.LastSeen != nil {
		if !validPrivacyChoice(*in.LastSeen) {
			return nil, fmt.Errorf("%w: invalid last_seen", ErrInvalid)
		}
		if err := s.db.UpdateUserPrivacy(ctx, id, "last_seen", *in.LastSeen); err != nil {
			return nil, err
		}
	}

	if in.Username != nil && *in.Username != current.Username && *in.Username != "" {
		if !validUsername(*in.Username) {
			return nil, fmt.Errorf("%w: invalid username", ErrInvalid)
		}
		if err := s.db.SetUsername(ctx, id, *in.Username); err != nil {
			if errors.Is(err, store.ErrExists) {
				return nil, ErrTaken
			}
			return nil, err
		}
		u.Username = *in.Username
	}

	if in.Avatar != nil {
		var av *string
		if *in.Avatar != "" {
			v := *in.Avatar
			av = &v
		}
		updated, err := s.db.SetUserAvatar(ctx, id, av)
		if err != nil {
			return nil, err
		}
		u = updated
	}
	// The subject is the user, and the old and new username are both in the row
	// because taking another person's handle is the impersonation this exists to
	// catch -- a bare "username changed" would not tell a reviewer what it changed
	// to. The remaining fields are named rather than valued: a display name or bio
	// edit is not an incident, and copying one into the log would make every
	// profile tweak a row someone later has to read.
	detail := map[string]any{"fields": changedFields(in)}
	if in.Username != nil && *in.Username != current.Username && *in.Username != "" {
		detail["username_from"] = current.Username
		detail["username_to"] = *in.Username
	}
	audit.Record(ctx, s.audit, audit.Entry{
		Actor:      id,
		Action:     audit.ActionUserProfileUpdate,
		TargetKind: audit.TargetUser,
		TargetID:   id,
		Detail:     detail,
	})
	return ToProto(u, true), nil
}

// changedFields names the fields the request actually carried, so the audit row
// says "changed a display name" rather than restating its value.
func changedFields(in UpdateIn) []string {
	var out []string
	if in.DisplayName != nil {
		out = append(out, "display_name")
	}
	if in.Username != nil {
		out = append(out, "username")
	}
	if in.Bio != nil {
		out = append(out, "bio")
	}
	if in.LastSeen != nil {
		out = append(out, "privacy.last_seen")
	}
	if in.Avatar != nil {
		out = append(out, "avatar")
	}
	return out
}

// bucket guards blank display names without importing extra validation deps.
func bucket(s string) string { return s }

func validUsername(u string) bool {
	if len(u) < 3 || len(u) > 32 {
		return false
	}
	for _, r := range u {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '.' {
			continue
		}
		return false
	}
	return true
}
