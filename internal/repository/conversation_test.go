package repository

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
)

func TestConversationRepositoryLifecycle(t *testing.T) {
	repo, err := Open("sqlite:///" + filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()

	ctx := context.Background()
	if _, err := repo.ConversationByExternalID(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("ConversationByExternalID(missing) error = %v, want ErrNotFound", err)
	}

	created, err := repo.SaveConversation(ctx, Conversation{
		ExternalID:             "ext-1",
		ConversationID:         "cgpt-conv-1",
		ParentMessageID:        "msg-1",
		LastAssistantMessageID: "asst-1",
		AccountEmail:           "a@example.com",
	})
	if err != nil {
		t.Fatalf("SaveConversation(create): %v", err)
	}
	if created.ID == 0 || created.CreatedAt == "" || created.UpdatedAt == "" {
		t.Fatalf("unexpected created record: %#v", created)
	}

	loaded, err := repo.ConversationByExternalID(ctx, "ext-1")
	if err != nil {
		t.Fatalf("ConversationByExternalID(ext-1): %v", err)
	}
	if loaded.ConversationID != "cgpt-conv-1" || loaded.ParentMessageID != "msg-1" || loaded.LastAssistantMessageID != "asst-1" || loaded.AccountEmail != "a@example.com" {
		t.Fatalf("unexpected loaded record: %#v", loaded)
	}

	loaded.ParentMessageID = "msg-2"
	loaded.LastAssistantMessageID = "asst-2"
	updated, err := repo.SaveConversation(ctx, loaded)
	if err != nil {
		t.Fatalf("SaveConversation(update): %v", err)
	}
	if updated.ID != created.ID || updated.CreatedAt != created.CreatedAt || updated.ParentMessageID != "msg-2" || updated.LastAssistantMessageID != "asst-2" {
		t.Fatalf("unexpected updated record: %#v", updated)
	}
}
