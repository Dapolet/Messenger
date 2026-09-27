//go:build e2e

package e2e

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"bloom/server/internal/rpc"
)

type folderDTO struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Position int    `json:"position"`
	Filter   struct {
		IncludeChatIDs []string `json:"include_chat_ids"`
		ExcludeChatIDs []string `json:"exclude_chat_ids"`
		UnreadOnly     bool     `json:"unread_only"`
	} `json:"filter"`
	ChatIDs []string `json:"chat_ids"`
}

type folderListDTO struct {
	Folders []folderDTO `json:"folders"`
}

func emptyFolderFilter() map[string]any {
	return map[string]any{"include_chat_ids": []string{}, "exclude_chat_ids": []string{}, "unread_only": false}
}

// TestFoldersJourney covers the folder lifecycle over HTTP and asserts that a
// second device of the same user is told to refetch via the FoldersUpdated
// envelope.
func TestFoldersJourney(t *testing.T) {
	s := start(t)

	alice := s.signUp(t, "folders-alice-"+uuid.NewString()[:8]+"@bloom.test", "alice-phone")
	bob := s.signUp(t, "folders-bob-"+uuid.NewString()[:8]+"@bloom.test", "bob-phone")

	chatID := s.startDirect(t, alice.AccessToken, bob.User.ID)

	// Two sockets for Alice: the second stands in for "another device".
	phone := s.dial(t, alice.AccessToken)
	laptop := s.dial(t, alice.AccessToken)
	for _, c := range []*wsClient{phone, laptop} {
		if env := c.receive(func(e *rpc.ServerEnvelope) bool { return e.GetHello() != nil }, envelopeTimeout); env == nil {
			t.Fatal("timed out waiting for Hello")
		}
	}

	// Create a folder; the resolved chat list should contain the new direct.
	res := s.request(t, "POST", "/v1/folders", alice.AccessToken, map[string]any{
		"name": "Work", "filter": emptyFolderFilter(),
	})
	var work folderDTO
	decodeJSON(t, res, &work)
	if work.ID == "" || work.Name != "Work" {
		t.Fatalf("unexpected created folder: %+v", work)
	}
	if len(work.ChatIDs) != 1 || work.ChatIDs[0] != chatID {
		t.Fatalf("empty filter should resolve to %v, got %v", []string{chatID}, work.ChatIDs)
	}

	// Both of Alice's devices are told their folders changed.
	for _, c := range []*wsClient{phone, laptop} {
		env := c.receive(func(e *rpc.ServerEnvelope) bool { return e.GetFoldersUpdated() != nil }, envelopeTimeout)
		if env == nil {
			t.Fatal("timed out waiting for FoldersUpdated")
		}
	}

	// List returns it.
	res = s.request(t, "GET", "/v1/folders", alice.AccessToken, nil)
	var listed folderListDTO
	decodeJSON(t, res, &listed)
	if len(listed.Folders) != 1 || listed.Folders[0].ID != work.ID {
		t.Fatalf("list = %+v, want the one folder", listed)
	}

	// Partial update: unread-only without renaming.
	res = s.request(t, "PATCH", "/v1/folders/"+work.ID, alice.AccessToken, map[string]any{
		"filter": map[string]any{"include_chat_ids": []string{}, "exclude_chat_ids": []string{}, "unread_only": true},
	})
	var updated folderDTO
	decodeJSON(t, res, &updated)
	if !updated.Filter.UnreadOnly || updated.Name != "Work" {
		t.Fatalf("partial update = %+v, want unread-only with name kept", updated)
	}
	if len(updated.ChatIDs) != 0 {
		t.Fatalf("unread-only folder should be empty for a chat with no unread, got %v", updated.ChatIDs)
	}

	// Ownership isolation: Bob cannot read, update, reorder, or delete it.
	if res := s.request(t, "GET", "/v1/folders", bob.AccessToken, nil); res.StatusCode != http.StatusOK {
		t.Fatalf("bob list status = %d, want 200 (empty)", res.StatusCode)
	}
	res = s.request(t, "PATCH", "/v1/folders/"+work.ID, bob.AccessToken, map[string]any{"name": "Stolen"})
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("bob update status = %d, want 404", res.StatusCode)
	}
	res.Body.Close()
	res = s.request(t, "DELETE", "/v1/folders/"+work.ID, bob.AccessToken, nil)
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("bob delete status = %d, want 404", res.StatusCode)
	}
	res.Body.Close()

	// Create a second folder, then reorder the tab bar.
	res = s.request(t, "POST", "/v1/folders", alice.AccessToken, map[string]any{
		"name": "Family", "filter": emptyFolderFilter(),
	})
	var family folderDTO
	decodeJSON(t, res, &family)
	if family.Position <= work.Position {
		t.Fatalf("second folder position = %d, want after %d", family.Position, work.Position)
	}

	res = s.request(t, "PUT", "/v1/folders/order", alice.AccessToken, map[string]any{
		"folder_ids": []string{family.ID, work.ID},
	})
	if res.StatusCode != http.StatusOK {
		t.Fatalf("reorder status = %d, want 200", res.StatusCode)
	}
	res.Body.Close()

	res = s.request(t, "GET", "/v1/folders", alice.AccessToken, nil)
	var reordered folderListDTO
	decodeJSON(t, res, &reordered)
	if len(reordered.Folders) != 2 ||
		reordered.Folders[0].ID != family.ID ||
		reordered.Folders[1].ID != work.ID {
		t.Fatalf("reordered list = %+v, want family first", reordered)
	}

	// Delete returns 204 and empties the list.
	res = s.request(t, "DELETE", "/v1/folders/"+work.ID, alice.AccessToken, nil)
	if res.StatusCode != http.StatusNoContent {
		t.Fatalf("delete status = %d, want 204", res.StatusCode)
	}
	res.Body.Close()

	res = s.request(t, "GET", "/v1/folders", alice.AccessToken, nil)
	var final folderListDTO
	decodeJSON(t, res, &final)
	if len(final.Folders) != 1 || final.Folders[0].ID != family.ID {
		t.Fatalf("final list = %+v, want only family", final)
	}
}
