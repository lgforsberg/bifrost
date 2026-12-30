package mail

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/lgforsberg/bifrost/internal/testimap"
)

// A connection has one selected mailbox, and a UID means something only
// inside it. Two operations on one client must therefore not interleave: the
// second's SELECT would move the first's STORE and EXPUNGE to another folder,
// where the same number is a different message.
func TestIMAPClient_OperationsOnOneClientDoNotInterleave(t *testing.T) {
	selecting := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once

	client, _ := newTestIMAPClientWithHooks(t, AccountConfig{}, testimap.Hooks{
		// Hold the delete at its SELECT, the way a slow server would, so
		// that the other call has time to get in behind it.
		OnSelect: func(mailbox string) error {
			if mailbox == "Archive" {
				once.Do(func() {
					close(selecting)
					<-release
				})
			}
			return nil
		},
	})
	ctx := context.Background()

	if err := client.CreateFolder(ctx, "Archive"); err != nil {
		t.Fatalf("CreateFolder: %v", err)
	}
	inboxUID := appendTestMessage(t, client, "INBOX", "Keep me")
	archiveUID := appendTestMessage(t, client, "Archive", "Delete me")
	if inboxUID != archiveUID {
		t.Fatalf("the test needs one UID in both folders, got %d and %d", inboxUID, archiveUID)
	}

	deleted := make(chan error, 1)
	go func() { deleted <- client.DeleteMessages(ctx, "Archive", []uint32{archiveUID}) }()
	<-selecting

	read := make(chan error, 1)
	go func() {
		_, err := client.FetchFlags(ctx, "INBOX", inboxUID)
		read <- err
	}()
	// Long enough for the second call's SELECT to be on the wire, were
	// nothing holding it back.
	time.Sleep(200 * time.Millisecond)
	close(release)

	if err := <-deleted; err != nil {
		t.Fatalf("DeleteMessages: %v", err)
	}
	if err := <-read; err != nil {
		t.Fatalf("FetchFlags: %v", err)
	}

	inbox, err := client.ListEnvelopes(ctx, "INBOX", 10, 0)
	if err != nil {
		t.Fatalf("ListEnvelopes INBOX: %v", err)
	}
	if got := subjectsOf(inbox); len(got) != 1 || got[0] != "Keep me" {
		t.Errorf("INBOX holds %v, want [Keep me]: the delete landed in the wrong folder", got)
	}
	archive, err := client.ListEnvelopes(ctx, "Archive", 10, 0)
	if err != nil {
		t.Fatalf("ListEnvelopes Archive: %v", err)
	}
	if len(archive) != 0 {
		t.Errorf("Archive still holds %v, want it empty", subjectsOf(archive))
	}
}
