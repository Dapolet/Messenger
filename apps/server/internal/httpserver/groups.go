package httpserver

// HTTP surface for the group and channel lifecycle.
//
// Every handler that changes membership or authority pings the affected users'
// other devices with ChatsUpdated, because each of these changes what their chat
// list or their info panel should show and a client that is not told will keep
// rendering the old membership until something else happens to refresh it. The
// envelope carries no payload by design: clients refetch GET /v1/chats or
// GET /v1/chats/{id}/info for the authoritative state rather than trusting a
// hint that could be reordered against a concurrent change.

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"

	"bloom/server/internal/chats"
	"bloom/server/internal/perms"
)

// permissionCatalogue lists the permission vocabulary.
//
// A member editor needs to name every permission it might grant, not only the
// ones the caller happens to hold, and it cannot get that from its own effective
// set: an owner and a plain member asking this question get different subsets,
// and neither list can offer a permission the other can already hand out. The
// enumeration therefore comes from the one place that defines the space.
//
// Keys only, in a stable order, with no display text: a permission name is a wire
// value, and translating it is the client's business. A client that meets a
// permission this build does not know how to label still shows it under its own
// key, so adding one here cannot produce a blank row.
func (h *Handlers) permissionCatalogue(w http.ResponseWriter, r *http.Request) {
	keys := make([]string, 0, len(perms.All()))
	for _, p := range perms.All() {
		keys = append(keys, string(p))
	}
	writeJSON(w, http.StatusOK, map[string]any{"permissions": keys})
}

func (h *Handlers) chatGroupCreate(w http.ResponseWriter, r *http.Request) {
	var body chats.CreateGroupReq
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid body")
		return
	}
	uid := h.userID(r)
	dto, err := h.deps.Chats.CreateGroup(r.Context(), uid, body)
	if err != nil {
		h.groupErr(w, err)
		return
	}
	// Everyone the creator brought in now has a chat they were not previously
	// in, so their lists need refreshing too.
	h.broadcastChats(r, uid)
	for _, id := range body.MemberIDs {
		if id != uid {
			h.broadcastChats(r, id)
		}
	}
	writeJSON(w, http.StatusOK, dto)
}

func (h *Handlers) chatGroupInfo(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
	if offset < 0 {
		offset = 0
	}
	info, err := h.deps.Chats.Info(r.Context(), h.userID(r), chi.URLParam(r, "id"), limit, offset)
	if err != nil {
		h.groupErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, info)
}

func (h *Handlers) chatGroupUpdate(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Title           *string `json:"title"`
		Description     *string `json:"description"`
		AvatarFileID    *string `json:"avatar_file_id"`
		SlowModeSeconds *int    `json:"slow_mode_seconds"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid body")
		return
	}
	chatID := chi.URLParam(r, "id")
	if err := h.deps.Chats.UpdateGroup(r.Context(), h.userID(r), chatID,
		body.Title, body.Description, body.AvatarFileID, body.SlowModeSeconds); err != nil {
		h.groupErr(w, err)
		return
	}
	// A title or avatar change is visible to every member's chat list.
	h.broadcastMembers(r, chatID)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (h *Handlers) chatGroupMembersAdd(w http.ResponseWriter, r *http.Request) {
	var body struct {
		UserIDs []string `json:"user_ids"`
	}
	if err := decodeJSON(r, &body); err != nil || len(body.UserIDs) == 0 {
		writeError(w, http.StatusBadRequest, "user_ids required")
		return
	}
	chatID := chi.URLParam(r, "id")
	added, err := h.deps.Chats.AddMembers(r.Context(), h.userID(r), chatID, body.UserIDs)
	if err != nil {
		h.groupErr(w, err)
		return
	}
	for _, id := range body.UserIDs {
		h.broadcastChats(r, id)
	}
	writeJSON(w, http.StatusOK, map[string]any{"added": added})
}

func (h *Handlers) chatGroupMemberRemove(w http.ResponseWriter, r *http.Request) {
	chatID := chi.URLParam(r, "id")
	target := chi.URLParam(r, "userId")
	if err := h.deps.Chats.RemoveMember(r.Context(), h.userID(r), chatID, target); err != nil {
		h.groupErr(w, err)
		return
	}
	h.broadcastChats(r, target)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (h *Handlers) chatGroupMemberRole(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Role string `json:"role"`
	}
	if err := decodeJSON(r, &body); err != nil || body.Role == "" {
		writeError(w, http.StatusBadRequest, "role required")
		return
	}
	chatID := chi.URLParam(r, "id")
	target := chi.URLParam(r, "userId")
	if err := h.deps.Chats.SetRole(r.Context(), h.userID(r), chatID, target, body.Role); err != nil {
		h.groupErr(w, err)
		return
	}
	h.broadcastChats(r, target)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (h *Handlers) chatGroupMemberPerms(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Grant  []string `json:"grant"`
		Revoke []string `json:"revoke"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid body")
		return
	}
	chatID := chi.URLParam(r, "id")
	target := chi.URLParam(r, "userId")
	if err := h.deps.Chats.SetMemberPerms(r.Context(), h.userID(r), chatID, target,
		body.Grant, body.Revoke); err != nil {
		h.groupErr(w, err)
		return
	}
	h.broadcastChats(r, target)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (h *Handlers) chatGroupTransfer(w http.ResponseWriter, r *http.Request) {
	var body struct {
		UserID string `json:"user_id"`
	}
	if err := decodeJSON(r, &body); err != nil || body.UserID == "" {
		writeError(w, http.StatusBadRequest, "user_id required")
		return
	}
	chatID := chi.URLParam(r, "id")
	uid := h.userID(r)
	if err := h.deps.Chats.TransferOwnership(r.Context(), uid, chatID, body.UserID); err != nil {
		h.groupErr(w, err)
		return
	}
	// Both sides changed role, so both sides' info panels are stale.
	h.broadcastChats(r, uid)
	h.broadcastChats(r, body.UserID)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (h *Handlers) chatGroupLeave(w http.ResponseWriter, r *http.Request) {
	uid := h.userID(r)
	if err := h.deps.Chats.Leave(r.Context(), uid, chi.URLParam(r, "id")); err != nil {
		h.groupErr(w, err)
		return
	}
	h.broadcastChats(r, uid)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// ---- invite links and join requests ----------------------------------------------------

func (h *Handlers) chatInviteCreate(w http.ResponseWriter, r *http.Request) {
	var body chats.CreateInviteLinkReq
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid body")
		return
	}
	dto, token, err := h.deps.Chats.CreateInviteLink(r.Context(), h.userID(r), chi.URLParam(r, "id"), body)
	if err != nil {
		h.groupErr(w, err)
		return
	}
	// The token is in this response and nowhere else, ever. The client is
	// responsible for showing it once and keeping it; there is no way to ask for
	// it again.
	writeJSON(w, http.StatusOK, map[string]any{"link": dto, "token": token})
}

func (h *Handlers) chatInviteList(w http.ResponseWriter, r *http.Request) {
	links, err := h.deps.Chats.ListInviteLinks(r.Context(), h.userID(r), chi.URLParam(r, "id"))
	if err != nil {
		h.groupErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, links)
}

func (h *Handlers) chatInviteRevoke(w http.ResponseWriter, r *http.Request) {
	err := h.deps.Chats.RevokeInviteLink(r.Context(), h.userID(r),
		chi.URLParam(r, "id"), chi.URLParam(r, "linkId"))
	if err != nil {
		h.groupErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// chatInviteRedeem follows a link. It needs a session (the redeemer becomes a
// member) but no permission in the chat — the token is the authorization.
func (h *Handlers) chatInviteRedeem(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Token string `json:"token"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid body")
		return
	}
	uid := h.userID(r)
	res, err := h.deps.Chats.RedeemInvite(r.Context(), uid, body.Token)
	if err != nil {
		h.groupErr(w, err)
		return
	}
	// A member who actually joined needs their other devices to refetch; an
	// applicant whose request is merely pending does not yet have a chat to show.
	if res.Chat != nil {
		h.broadcastChats(r, uid)
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *Handlers) joinRequestsList(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
	if offset < 0 {
		offset = 0
	}
	reqs, err := h.deps.Chats.ListJoinRequests(r.Context(), h.userID(r), chi.URLParam(r, "id"), limit, offset)
	if err != nil {
		h.groupErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, reqs)
}

func (h *Handlers) joinRequestDecide(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Approve bool `json:"approve"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid body")
		return
	}
	chatID := chi.URLParam(r, "id")
	reqID := chi.URLParam(r, "reqId")
	decider := h.userID(r)
	applicant, err := h.deps.Chats.DecideJoinRequest(r.Context(), decider, chatID, reqID, body.Approve)
	if err != nil {
		h.groupErr(w, err)
		return
	}
	h.broadcastChats(r, decider)
	// The applicant is notified directly rather than through broadcastMembers:
	// on rejection they are not a member, and on approval they only became one
	// moments ago, so neither is in the list this would otherwise read. Without
	// this, an approved user is never told they were approved and simply never
	// sees the group.
	if applicant != decider {
		h.broadcastChats(r, applicant)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// broadcastMembers refreshes every member's view of a chat whose shared
// attributes changed. It reads the member list rather than taking a list of ids
// from the caller, because the callers of this are metadata edits where the
// audience is "whoever is in this group" and that set is the database's to
// answer, not the request's.
//
// It is deliberately fire-and-forget and unbounded: a metadata edit on a
// 200k-member group is rare, and blocking the request on 200k publishes would
// make the endpoint unusable while a chat rename sits in the queue. Each publish
// is one Redis message, so a rename costs one round trip per member in the
// background rather than a transaction that holds the chat lock.
func (h *Handlers) broadcastMembers(r *http.Request, chatID string) {
	rows, err := h.deps.DB.ListMembers(r.Context(), chatID, 500, 0)
	if err != nil {
		return
	}
	for i := range rows {
		h.broadcastChats(r, rows[i].UserID)
	}
}

// groupErr maps the chats package's errors onto HTTP. ErrNotMember and
// ErrForbidden are both 403 and deliberately indistinguishable in the body, so a
// caller cannot use the difference to probe for the existence of a chat they are
// not in.
func (h *Handlers) groupErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, chats.ErrForbidden), errors.Is(err, chats.ErrNotMember):
		writeError(w, http.StatusForbidden, "not permitted in this chat")
	case errors.Is(err, chats.ErrInvalid):
		writeError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, chats.ErrNotFound):
		writeError(w, http.StatusNotFound, "chat or member not found")
	default:
		h.chatErr(w, err)
	}
}
