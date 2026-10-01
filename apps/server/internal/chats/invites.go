package chats

// Invite links and join requests.
//
// The shape of the feature: a member with CanManageInviteLinks mints a link, the
// link is handed out, and whoever follows it either joins immediately or lands in
// the approval queue depending on how the link was made. Approval consumes the
// link, so a link with max_uses = 1 admits exactly one person whichever door
// they came through.
//
// Two deliberate boundaries:
//
//   - Redeeming does not require any permission, because the redeemer is by
//     definition not yet a member and has nothing to be authorized against. The
//     link token *is* the authorization, which is why it is 256 bits of
//     crypto/rand and why only its sha256 is ever stored.
//   - Applications are link-gated. There is no "apply to any chat id you know"
//     endpoint, because that would let anyone who learns a group id fill its
//     approval queue, and an approval queue is a thing a human has to work
//     through. To be discoverable a group needs a link.

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"bloom/server/internal/audit"
	"bloom/server/internal/perms"
	"bloom/server/internal/store"
)

const (
	// InviteTokenBytes is the entropy behind a link. 32 bytes is the standard
	// width for an unguessable bearer token; there is no rate limit on guessing
	// it because the search space makes that irrelevant.
	InviteTokenBytes = 32
	MaxInviteLabel   = 64
	MaxJoinNoteLen   = 512
	// MaxInviteUses bounds a single-use link count so a caller cannot ask for
	// max_uses = 2^31 and then wonder why the int column exists.
	MaxInviteUses = 100000
)

// InviteLinkDTO is a link as the client sees it. It never carries the token:
// the plaintext exists only in the response to CreateInviteLink and is not
// recoverable afterwards, so a client that loses it must mint a new link.
type InviteLinkDTO struct {
	ID               string  `json:"id"`
	Label            string  `json:"label"`
	RequiresApproval bool    `json:"requires_approval"`
	MaxUses          *int    `json:"max_uses,omitempty"`
	UseCount         int     `json:"use_count"`
	ExpiresAt        *string `json:"expires_at,omitempty"`
	CreatedAt        string  `json:"created_at"`
	CreatedBy        string  `json:"created_by"`
}

// CreateInviteLinkReq is the request body.
type CreateInviteLinkReq struct {
	Label            string `json:"label"`
	RequiresApproval bool   `json:"requires_approval"`
	MaxUses          *int   `json:"max_uses"`
	ExpiresInSeconds *int   `json:"expires_in_seconds"`
}

// RedeemResult tells the client what following a link actually did, because the
// three outcomes are all "ok" from the client's point of view and lead to three
// different screens.
type RedeemResult struct {
	// ChatID is the group the link belongs to. Present even when Pending is set,
	// so a client can show "request sent to <group>" without a second call.
	ChatID string `json:"chat_id"`
	// Pending means the chat requires approval and a join request now exists.
	Pending bool `json:"pending"`
	// AlreadyMember means the caller was already in; no use was consumed.
	AlreadyMember bool `json:"already_member"`
	// Chat is the chat-list DTO, present only when the caller actually joined.
	Chat *DTO `json:"chat,omitempty"`
}

// CreateInviteLink mints a link. Requires CanManageInviteLinks.
//
// The token is returned once, in the Link field, and never again.
func (s *Service) CreateInviteLink(ctx context.Context, uid, chatID string, req CreateInviteLinkReq) (*InviteLinkDTO, string, error) {
	if _, _, err := s.authorize(ctx, uid, chatID, perms.CanManageInviteLinks); err != nil {
		return nil, "", err
	}
	label := strings.TrimSpace(req.Label)
	if len(label) > MaxInviteLabel {
		return nil, "", fmt.Errorf("%w: label max %d chars", ErrInvalid, MaxInviteLabel)
	}
	if req.MaxUses != nil && (*req.MaxUses < 1 || *req.MaxUses > MaxInviteUses) {
		return nil, "", fmt.Errorf("%w: max_uses must be 1..%d", ErrInvalid, MaxInviteUses)
	}
	var expiresAt *time.Time
	if req.ExpiresInSeconds != nil {
		secs := int64(*req.ExpiresInSeconds)
		if secs < 60 || secs > 365*24*3600 {
			return nil, "", fmt.Errorf("%w: expiry must be 60s..365d", ErrInvalid)
		}
		t := time.Now().Add(time.Duration(secs) * time.Second)
		expiresAt = &t
	}

	token, err := newInviteToken()
	if err != nil {
		return nil, "", err
	}
	link, err := s.db.CreateInviteLink(ctx, store.CreateInviteParams{
		ConversationID:   chatID,
		CreatedBy:        uid,
		TokenHash:        hashInviteToken(token),
		Label:            label,
		RequiresApproval: req.RequiresApproval,
		MaxUses:          req.MaxUses,
		ExpiresAt:        expiresAt,
	})
	if err != nil {
		return nil, "", err
	}
	// The link id, never the token. The token is a bearer credential that
	// admits anybody who holds it and is not recoverable from the row, so it is
	// returned exactly once above and deliberately not written anywhere: an
	// audit log is read far more widely than the response that carried it, and a
	// leaked audit table would leak every live invite.
	audit.Record(ctx, s.audit, audit.Entry{
		Actor:      uid,
		Action:     audit.ActionInviteCreate,
		TargetKind: audit.TargetChat,
		TargetID:   chatID,
		Detail: map[string]any{
			"link_id":           link.ID,
			"label":             label,
			"requires_approval": req.RequiresApproval,
			"max_uses":          req.MaxUses,
		},
	})
	return inviteDTO(link), token, nil
}

// ListInviteLinks returns the chat's live links. Requires CanManageInviteLinks.
func (s *Service) ListInviteLinks(ctx context.Context, uid, chatID string) ([]InviteLinkDTO, error) {
	if _, _, err := s.authorize(ctx, uid, chatID, perms.CanManageInviteLinks); err != nil {
		return nil, err
	}
	links, err := s.db.ListLiveInviteLinks(ctx, chatID)
	if err != nil {
		return nil, err
	}
	out := make([]InviteLinkDTO, 0, len(links))
	for i := range links {
		out = append(out, *inviteDTO(&links[i]))
	}
	return out, nil
}

// RevokeInviteLink kills a link. Requires CanManageInviteLinks.
//
// A second revoke of the same link is not an error: revoking is idempotent
// because the caller's intent ("this link must not work any more") is already
// satisfied, and a client retrying after a dropped response should not have to
// distinguish that from a real failure.
func (s *Service) RevokeInviteLink(ctx context.Context, uid, chatID, linkID string) error {
	if _, _, err := s.authorize(ctx, uid, chatID, perms.CanManageInviteLinks); err != nil {
		return err
	}
	_, err := s.db.RevokeInviteLink(ctx, chatID, linkID)
	if err != nil {
		return err
	}
	audit.Record(ctx, s.audit, audit.Entry{
		Actor:      uid,
		Action:     audit.ActionInviteRevoke,
		TargetKind: audit.TargetChat,
		TargetID:   chatID,
		Detail:     map[string]any{"link_id": linkID},
	})
	return nil
}

// RedeemInvite follows a link.
//
// Every way this can fail for a link that is not usable — wrong token, revoked,
// expired, exhausted — returns the same error, so the endpoint cannot be used to
// learn which links a group has issued or which are still live.
func (s *Service) RedeemInvite(ctx context.Context, uid, token string) (*RedeemResult, error) {
	token = strings.TrimSpace(token)
	if token == "" {
		return nil, fmt.Errorf("%w: token required", ErrInvalid)
	}
	link, err := s.db.InviteLinkByTokenHash(ctx, hashInviteToken(token))
	if errors.Is(err, store.ErrLinkDead) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	// Already in: report success without consuming a use, so following a link you
	// are already in does not burn one of its limited uses on nobody.
	if ok, err := s.db.IsMember(ctx, uid, link.ConversationID); err != nil {
		return nil, err
	} else if ok {
		return &RedeemResult{ChatID: link.ConversationID, AlreadyMember: true}, nil
	}

	if link.RequiresApproval {
		if _, _, err := s.db.CreateJoinRequest(ctx, link.ConversationID, uid, &link.ID, ""); err != nil {
			return nil, err
		}
		return &RedeemResult{ChatID: link.ConversationID, Pending: true}, nil
	}

	// Open link: consume the use and add the member in one transaction, so a link
	// with a single use cannot admit two people by racing.
	if err := s.db.WithTx(ctx, func(tx pgx.Tx) error {
		if err := s.db.ConsumeInviteLinkTx(ctx, tx, link.ID); err != nil {
			return err
		}
		_, err := s.db.AddMembersTx(ctx, tx, link.ConversationID, []string{uid})
		return err
	}); errors.Is(err, store.ErrLinkDead) {
		return nil, ErrNotFound
	} else if err != nil {
		return nil, err
	}
	dto, err := s.dtoByID(ctx, uid, link.ConversationID)
	if err != nil {
		return nil, err
	}
	return &RedeemResult{ChatID: link.ConversationID, Chat: dto}, nil
}

// JoinRequestDTO is one row of the approval queue.
type JoinRequestDTO struct {
	ID           string  `json:"id"`
	UserID       string  `json:"user_id"`
	Username     string  `json:"username"`
	DisplayName  string  `json:"display_name"`
	AvatarFileID *string `json:"avatar_file_id,omitempty"`
	Note         string  `json:"note"`
	CreatedAt    string  `json:"created_at"`
}

// ListJoinRequests returns the pending queue. Requires CanReviewJoinRequests.
func (s *Service) ListJoinRequests(ctx context.Context, uid, chatID string, limit, offset int) ([]JoinRequestDTO, error) {
	if _, _, err := s.authorize(ctx, uid, chatID, perms.CanReviewJoinRequests); err != nil {
		return nil, err
	}
	rows, err := s.db.ListPendingJoinRequests(ctx, chatID, limit, offset)
	if err != nil {
		return nil, err
	}
	out := make([]JoinRequestDTO, 0, len(rows))
	for i := range rows {
		r := &rows[i]
		out = append(out, JoinRequestDTO{
			ID:           r.ID,
			UserID:       r.UserID,
			Username:     r.Username,
			DisplayName:  r.DisplayName,
			AvatarFileID: r.AvatarFileID,
			Note:         r.Note,
			CreatedAt:    r.CreatedAt.UTC().Format(time.RFC3339),
		})
	}
	return out, nil
}

// DecideJoinRequest approves or rejects an application, and returns the
// applicant's user id so the caller can notify them.
//
// Requires CanReviewJoinRequests. There is no rank check beyond that, and
// deliberately so: approval adds the applicant as a plain member, so an admin
// working the queue cannot mint an authority they do not themselves hold.
//
// On approval the invite link the applicant used is consumed in the same
// transaction as the membership add, so max_uses counts people who got in
// rather than people who knocked. A link that died between the application and
// the decision does not block the approval — an admin looking at a queue should
// be able to let somebody in — but the use is not counted either, because the
// membership is being granted by the admin, not by the link.
func (s *Service) DecideJoinRequest(ctx context.Context, uid, chatID, reqID string, approve bool) (string, error) {
	if _, _, err := s.authorize(ctx, uid, chatID, perms.CanReviewJoinRequests); err != nil {
		return "", err
	}
	req, err := s.db.JoinRequestByID(ctx, reqID)
	if errors.Is(err, store.ErrNotFound) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", err
	}
	// A request id from another chat must not be decidable through this chat's
	// authority, even by someone who could decide it in its own chat.
	if req.ConversationID != chatID {
		return "", ErrNotFound
	}
	status := store.JoinRejected
	if approve {
		status = store.JoinApproved
	}
	err = s.db.WithTx(ctx, func(tx pgx.Tx) error {
		if err := s.db.ResolveJoinRequestTx(ctx, tx, reqID, status, uid, time.Now()); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return ErrNotFound
			}
			return err
		}
		if !approve {
			return nil
		}
		if req.InviteLinkID != nil {
			_ = s.db.ConsumeInviteLinkTx(ctx, tx, *req.InviteLinkID)
		}
		// Already a member (they joined by another route in the meantime) is not
		// an error; the decision is recorded and the add is a no-op.
		_, err := s.db.AddMembersTx(ctx, tx, chatID, []string{req.UserID})
		return err
	})
	if err != nil {
		return "", err
	}
	audit.Record(ctx, s.audit, audit.Entry{
		Actor:      uid,
		Action:     audit.ActionJoinRequestDecide,
		TargetKind: audit.TargetChat,
		TargetID:   chatID,
		Detail: map[string]any{
			"request_id": reqID,
			"user_id":    req.UserID,
			"approved":   approve,
		},
	})
	return req.UserID, nil
}

// helpers -------------------------------------------------------------------------------

// newInviteToken returns a fresh 256-bit URL-safe token.
func newInviteToken() (string, error) {
	buf := make([]byte, InviteTokenBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("chats: generate invite token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

// hashInviteToken is what gets stored and looked up. The lookup is an indexed
// equality on this digest, so redemption involves no comparison of the token
// itself and there is nothing for a timing side channel to observe.
func hashInviteToken(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}

func inviteDTO(l *store.InviteLink) *InviteLinkDTO {
	dto := &InviteLinkDTO{
		ID:               l.ID,
		Label:            l.Label,
		RequiresApproval: l.RequiresApproval,
		MaxUses:          l.MaxUses,
		UseCount:         l.UseCount,
		CreatedBy:        l.CreatedBy,
		CreatedAt:        l.CreatedAt.UTC().Format(time.RFC3339),
	}
	if l.ExpiresAt != nil {
		s := l.ExpiresAt.UTC().Format(time.RFC3339)
		dto.ExpiresAt = &s
	}
	return dto
}
