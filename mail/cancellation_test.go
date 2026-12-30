package mail

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/lgforsberg/bifrost/internal/testimap"
)

// secondClient connects another client to the server the first one uses, to
// look at the mailbox without going through a connection under test.
func secondClient(t *testing.T, first *IMAPClient) *IMAPClient {
	t.Helper()
	c := NewIMAPClient(first.config, discardLogger())
	if err := c.Connect(context.Background()); err != nil {
		t.Fatalf("connecting a second client: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// A caller that has given up, a request whose client went away, say, must
// not have its mail changed by a call it makes afterwards. The context that
// was given to Connect may be a different one and still be alive.
func TestIMAPClient_ACancelledCallSendsNothing(t *testing.T) {
	trace := &commandTrace{}
	var selects atomic.Int32
	client, _ := newTestIMAPClientWithHooks(t, AccountConfig{}, testimap.Hooks{
		Trace: trace.record,
		OnSelect: func(string) error {
			selects.Add(1)
			return nil
		},
	})
	live := context.Background()

	if err := client.CreateFolder(live, "Archive"); err != nil {
		t.Fatal(err)
	}
	uid := appendTestMessageWithFlags(t, client, "INBOX", "Still here", nil)

	ctx, cancel := context.WithCancel(live)
	cancel()

	raw := []byte("Subject: Late\r\n\r\nBody\r\n")
	calls := []struct {
		name string
		call func() error
	}{
		{"DeleteMessages", func() error { return client.DeleteMessages(ctx, "INBOX", []uint32{uid}) }},
		{"MoveMessages", func() error { return client.MoveMessages(ctx, []uint32{uid}, "INBOX", "Archive") }},
		{"MarkReadBatch", func() error { return client.MarkReadBatch(ctx, "INBOX", []uint32{uid}) }},
		{"FlagBatch", func() error { return client.FlagBatch(ctx, "INBOX", []uint32{uid}) }},
		{"AddKeyword", func() error { return client.AddKeyword(ctx, "INBOX", []uint32{uid}, "$Label") }},
		{"AppendMessage", func() error { _, err := client.AppendMessage(ctx, "INBOX", raw, nil); return err }},
		{"CreateFolder", func() error { return client.CreateFolder(ctx, "Late") }},
		{"RenameFolder", func() error { return client.RenameFolder(ctx, "Archive", "Late") }},
		{"DeleteFolder", func() error { return client.DeleteFolder(ctx, "Archive") }},
		{"FetchMessage", func() error { _, err := client.FetchMessage(ctx, "INBOX", uid, false); return err }},
		{"FetchRaw", func() error { _, err := client.FetchRaw(ctx, "INBOX", uid, false); return err }},
		{"FetchFlags", func() error { _, err := client.FetchFlags(ctx, "INBOX", uid); return err }},
		{"MessageSize", func() error { _, err := client.MessageSize(ctx, "INBOX", uid); return err }},
		{"CheckUIDsExist", func() error { _, err := client.CheckUIDsExist(ctx, "INBOX", []uint32{uid}); return err }},
		{"ListFolders", func() error { _, err := client.ListFolders(ctx); return err }},
		{"ListEnvelopes", func() error { _, err := client.ListEnvelopes(ctx, "INBOX", 10, 0); return err }},
		{"FolderStatus", func() error { _, err := client.FolderStatus(ctx, "INBOX"); return err }},
		{"Search", func() error { _, err := client.Search(ctx, "INBOX", SearchCriteria{Subject: "Still"}); return err }},
		{"TrashMessages", func() error { _, err := TrashMessages(ctx, client, "INBOX", []uint32{uid}); return err }},
		{"Archive", func() error { return Archive(ctx, client, "INBOX", []uint32{uid}) }},
	}
	for _, c := range calls {
		if err := c.call(); !errors.Is(err, context.Canceled) {
			t.Errorf("%s on a cancelled context: error = %v, want context.Canceled", c.name, err)
		}
	}

	if got := trace.seen(); len(got) != 0 {
		t.Errorf("the server was sent %v", got)
	}
	if n := selects.Load(); n != 0 {
		t.Errorf("the server was sent %d SELECTs", n)
	}

	// The client is still good, and nothing happened to the mail.
	if flags := flagsOf(t, client, "INBOX", uid); len(flags) != 0 {
		t.Errorf("flags are %v, want none", flags)
	}
	folders := folderNames(t, client)
	if !slices.Contains(folders, "Archive") || slices.Contains(folders, "Late") {
		t.Errorf("folders are %v", folders)
	}
	if page, err := client.ListEnvelopePage(live, "INBOX", 10, 0); err != nil || page.Total != 1 {
		t.Errorf("INBOX holds %d messages (error %v), want the one", page.Total, err)
	}
}

// Cancelled once the folder is selected and before anything is marked: the
// delete stops there, and says so.
func TestDeleteMessages_CancelledBeforeTheFirstChangeChangesNothing(t *testing.T) {
	trace := &commandTrace{}
	var armed atomic.Bool
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	client, _ := newTestIMAPClientWithHooks(t, AccountConfig{}, testimap.Hooks{
		Trace: trace.record,
		OnSelect: func(string) error {
			if armed.Load() {
				cancel()
			}
			return nil
		},
	})
	uid := appendTestMessage(t, client, "INBOX", "Still here")

	armed.Store(true)
	err := client.DeleteMessages(ctx, "INBOX", []uint32{uid})
	armed.Store(false)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("DeleteMessages: error = %v, want context.Canceled", err)
	}
	if got := trace.seen(); len(got) != 0 {
		t.Errorf("the server was sent %v after the call was cancelled", got)
	}
	if found := existing(t, secondClient(t, client), "INBOX", uid); len(found) != 1 {
		t.Errorf("the message is gone")
	}
}

// The same for a flag change.
func TestMarkRead_CancelledBeforeTheChangeChangesNothing(t *testing.T) {
	var armed atomic.Bool
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	client, _ := newTestIMAPClientWithHooks(t, AccountConfig{}, testimap.Hooks{
		OnSelect: func(string) error {
			if armed.Load() {
				cancel()
			}
			return nil
		},
	})
	uid := appendTestMessageWithFlags(t, client, "INBOX", "Unread", nil)

	armed.Store(true)
	err := client.MarkRead(ctx, "INBOX", uid)
	armed.Store(false)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("MarkRead: error = %v, want context.Canceled", err)
	}
	if flags := flagsOf(t, secondClient(t, client), "INBOX", uid); slices.Contains(flags, "\\Seen") {
		t.Errorf("the message was marked read: %v", flags)
	}
}

// A move on a server without MOVE is a copy and then a removal. Cancelled
// between the two, it must not go on to remove, and the error has to say
// that the mail is now in both places.
func TestMoveMessages_CancelledAfterTheCopySaysWhereTheMailIs(t *testing.T) {
	trace := &commandTrace{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	client, _ := newTestIMAPClientWithHooks(t, AccountConfig{}, testimap.Hooks{
		Caps: capsUIDPlus,
		Trace: func(command string) {
			trace.record(command)
			if command == "COPY" {
				cancel()
			}
		},
	})
	live := context.Background()
	if err := client.CreateFolder(live, "Archive"); err != nil {
		t.Fatal(err)
	}
	uid := appendTestMessage(t, client, "INBOX", "In two places")

	err := client.MoveMessages(ctx, []uint32{uid}, "INBOX", "Archive")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("MoveMessages: error = %v, want context.Canceled", err)
	}
	if !strings.Contains(err.Error(), "copied to Archive") || !strings.Contains(err.Error(), "still in INBOX") {
		t.Errorf("the error does not say where the messages are: %v", err)
	}
	if got := trace.seen(); !slices.Equal(got, []string{"COPY"}) {
		t.Errorf("the server was sent %v, want only the COPY", got)
	}

	other := secondClient(t, client)
	if found := existing(t, other, "INBOX", uid); len(found) != 1 {
		t.Errorf("the original is gone")
	}
	if page, err := other.ListEnvelopePage(live, "Archive", 10, 0); err != nil || page.Total != 1 {
		t.Errorf("Archive holds %d messages (error %v), want the copy", page.Total, err)
	}
}
