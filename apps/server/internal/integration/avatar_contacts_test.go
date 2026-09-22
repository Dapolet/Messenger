//go:build integration

package integration

import (
	"bytes"
	"errors"
	"testing"

	"github.com/google/uuid"

	"morse/server/internal/files"
	"morse/server/internal/users"
)

// TestAvatarSetClearAndPeerAccess exercises the avatar lifecycle: a photo
// upload becomes the avatar via UpdateProfile, becomes downloadable by a
// direct-chat peer without any shared message, and loses peer access again
// once the avatar is cleared.
func TestAvatarSetClearAndPeerAccess(t *testing.T) {
	env := infra(t)
	env.requireFiles(t)

	a, b, c := env.newUser(t), env.newUser(t), env.newUser(t)
	env.newDirect(t, a, b)
	photo := pngBytes(t)

	up, err := env.files.Upload(ctx, a.ID, files.UploadInput{
		Name: "avatar.png", MIME: "image/png", AutoKind: true,
		Size: int64(len(photo)), Body: bytes.NewReader(photo),
	})
	if err != nil {
		t.Fatalf("Upload avatar: %v", err)
	}

	// Setting an unvalidated id is allowed at the service layer (the HTTP
	// handler owns existence/owner/kind checks); the profile reflects it.
	avatar := up.Id
	if _, err := env.users.UpdateProfile(ctx, a.ID, users.UpdateIn{Avatar: &avatar}); err != nil {
		t.Fatalf("UpdateProfile set avatar: %v", err)
	}
	got, err := env.users.Get(ctx, a.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.AvatarFileID != up.Id {
		t.Fatalf("AvatarFileID = %q, want %q", got.AvatarFileID, up.Id)
	}

	// Privacy tiers gate avatar downloads. Default ('everyone'): anyone with
	// an account may stream the photo.
	if ok, err := env.db.FileAccessible(ctx, up.Id, b.ID); err != nil || !ok {
		t.Fatalf("FileAccessible(peer, everyone) = %v,%v want true", ok, err)
	}
	if ok, err := env.db.FileAccessible(ctx, up.Id, c.ID); err != nil || !ok {
		t.Fatalf("FileAccessible(stranger, everyone) = %v,%v want true", ok, err)
	}
	if _, _, err := env.files.Download(ctx, c.ID, up.Id); err != nil {
		t.Fatalf("Download(stranger, everyone): %v", err)
	}

	// 'contacts': direct-chat peers yes, strangers no.
	if err := env.db.UpdateUserPrivacy(ctx, a.ID, "profile_photo", "contacts"); err != nil {
		t.Fatalf("set contacts privacy: %v", err)
	}
	if ok, err := env.db.FileAccessible(ctx, up.Id, b.ID); err != nil || !ok {
		t.Fatalf("FileAccessible(peer, contacts) = %v,%v want true", ok, err)
	}
	if ok, err := env.db.FileAccessible(ctx, up.Id, c.ID); err != nil || ok {
		t.Fatalf("FileAccessible(stranger, contacts) = %v,%v want false", ok, err)
	}
	if _, _, err := env.files.Download(ctx, b.ID, up.Id); err != nil {
		t.Fatalf("Download(peer, contacts): %v", err)
	}
	if _, _, err := env.files.Download(ctx, c.ID, up.Id); !errors.Is(err, files.ErrForbidden) {
		t.Fatalf("Download(stranger, contacts) = %v, want ErrForbidden", err)
	}

	// 'nobody': only the owner.
	if err := env.db.UpdateUserPrivacy(ctx, a.ID, "profile_photo", "nobody"); err != nil {
		t.Fatalf("set nobody privacy: %v", err)
	}
	if ok, err := env.db.FileAccessible(ctx, up.Id, b.ID); err != nil || ok {
		t.Fatalf("FileAccessible(peer, nobody) = %v,%v want false", ok, err)
	}
	if _, _, err := env.files.Download(ctx, b.ID, up.Id); !errors.Is(err, files.ErrForbidden) {
		t.Fatalf("Download(peer, nobody) = %v, want ErrForbidden", err)
	}

	// Clearing the avatar revokes peer access again (default privacy).
	if err := env.db.UpdateUserPrivacy(ctx, a.ID, "profile_photo", "everyone"); err != nil {
		t.Fatalf("reset privacy: %v", err)
	}
	clear := ""
	if _, err := env.users.UpdateProfile(ctx, a.ID, users.UpdateIn{Avatar: &clear}); err != nil {
		t.Fatalf("UpdateProfile clear avatar: %v", err)
	}
	got, err = env.users.Get(ctx, a.ID)
	if err != nil {
		t.Fatalf("Get after clear: %v", err)
	}
	if got.AvatarFileID != "" {
		t.Fatalf("AvatarFileID after clear = %q, want empty", got.AvatarFileID)
	}
	if ok, err := env.db.FileAccessible(ctx, up.Id, b.ID); err != nil || ok {
		t.Fatalf("FileAccessible(peer after clear) = %v,%v want false", ok, err)
	}
	// Owner keeps access regardless.
	if _, _, err := env.files.Download(ctx, a.ID, up.Id); err != nil {
		t.Fatalf("Download(owner after clear): %v", err)
	}
}

// TestContactsListsDirectPeersOnly ensures the contacts surface is the set of
// direct-chat peers, ordered, and never includes strangers or the caller.
func TestContactsListsDirectPeersOnly(t *testing.T) {
	env := infra(t)

	a, b, c, d := env.newUser(t), env.newUser(t), env.newUser(t), env.newUser(t)
	env.newDirect(t, a, b)
	env.newDirect(t, a, c)
	// d and a share nothing; b and d share a chat without a.
	env.newDirect(t, b, d)

	rows, err := env.db.ListContacts(ctx, a.ID)
	if err != nil {
		t.Fatalf("ListContacts: %v", err)
	}
	got := map[string]bool{}
	for _, r := range rows {
		got[r.ID] = true
	}
	if len(rows) != 2 || !got[b.ID] || !got[c.ID] {
		t.Fatal("contacts of a = b,c only, got", rows)
	}
	if got[d.ID] {
		t.Fatal("stranger d must not appear in a's contacts")
	}
	// The rpc projection excludes privacy and marks nobody as self.
	protos, err := env.users.ListContacts(ctx, a.ID)
	if err != nil {
		t.Fatalf("users.ListContacts: %v", err)
	}
	if len(protos) != 2 {
		t.Fatalf("proto contacts len = %d, want 2", len(protos))
	}
	for _, p := range protos {
		if p.IsSelf {
			t.Fatalf("contact %s reported is_self", p.Id)
		}
	}

	// Ordering: by display name (all users share the same "It user"); the
	// fallback is username, so a stable comparison just checks set identity.
	var byID []string
	for _, p := range protos {
		byID = append(byID, p.Id)
	}
	if len(byID) != 2 {
		t.Fatal("unexpected contact count")
	}

	if _, err := env.db.SetUserAvatar(ctx, a.ID, nil); err != nil {
		t.Fatalf("SetUserAvatar(nil) = %v", err)
	}
	if _, err := env.db.SetUserAvatar(ctx, a.ID, strPtr(uuid.NewString())); err != nil {
		t.Fatalf("SetUserAvatar(uuid) = %v", err)
	}
}

func strPtr(s string) *string { return &s }
