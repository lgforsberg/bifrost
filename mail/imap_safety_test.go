package mail

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"

	"github.com/emersion/go-imap/v2"
	"github.com/lgforsberg/bifrost/internal/testimap"
)

// commandTrace collects what the test server was asked to do, from the
// server's goroutine.
type commandTrace struct {
	mu       sync.Mutex
	commands []string
}

func (tr *commandTrace) record(command string) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	tr.commands = append(tr.commands, command)
}

func (tr *commandTrace) seen() []string {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return slices.Clone(tr.commands)
}

// Capability sets of servers older than IMAP4rev2, which is where MOVE and
// UID EXPUNGE are optional.
var (
	capsBare    = imap.CapSet{imap.CapIMAP4rev1: {}}
	capsUIDPlus = imap.CapSet{imap.CapIMAP4rev1: {}, imap.CapUIDPlus: {}}
)

func flagsOf(t *testing.T, c *IMAPClient, folder string, uid uint32) []string {
	t.Helper()
	flags, err := c.FetchFlags(context.Background(), folder, uid)
	if err != nil {
		t.Fatalf("FetchFlags(%s, %d): %v", folder, uid, err)
	}
	return flags
}

func existing(t *testing.T, c *IMAPClient, folder string, uids ...uint32) []uint32 {
	t.Helper()
	found, err := c.CheckUIDsExist(context.Background(), folder, uids)
	if err != nil {
		t.Fatalf("CheckUIDsExist(%s): %v", folder, err)
	}
	return found
}

// A move the server refuses must leave the message where it was, untouched.
// The fallback for servers without MOVE used to queue the delete behind the
// copy without waiting to hear how the copy went.
func TestMoveMessages_ARefusedCopyKeepsTheSource(t *testing.T) {
	trace := &commandTrace{}
	client, _ := newTestIMAPClientWithHooks(t, AccountConfig{}, testimap.Hooks{
		Caps:       capsUIDPlus,
		RefuseCopy: true,
		Trace:      trace.record,
	})
	ctx := context.Background()
	if err := client.CreateFolder(ctx, "Archive"); err != nil {
		t.Fatal(err)
	}
	uid := appendTestMessage(t, client, "INBOX", "Keep me")

	if err := client.MoveMessages(ctx, []uint32{uid}, "INBOX", "Archive"); err == nil {
		t.Fatal("MoveMessages succeeded although the server refused the copy")
	}

	if got := trace.seen(); !slices.Equal(got, []string{"COPY"}) {
		t.Errorf("after the refused copy the server was sent %v, want only COPY", got)
	}
	if got := existing(t, client, "INBOX", uid); len(got) != 1 {
		t.Fatalf("the message is gone from INBOX after a failed move")
	}
	if flags := flagsOf(t, client, "INBOX", uid); slices.Contains(flags, "\\Deleted") {
		t.Errorf("the message is marked \\Deleted after a failed move: %v", flags)
	}
}

// Without MOVE the fallback copies, then removes exactly what it copied. A
// message somebody else had already marked \Deleted is not ours to expunge.
func TestMoveMessages_WithoutMoveRemovesOnlyWhatItCopied(t *testing.T) {
	trace := &commandTrace{}
	client, _ := newTestIMAPClientWithHooks(t, AccountConfig{}, testimap.Hooks{
		Caps:  capsUIDPlus,
		Trace: trace.record,
	})
	ctx := context.Background()
	if err := client.CreateFolder(ctx, "Archive"); err != nil {
		t.Fatal(err)
	}
	moved := appendTestMessage(t, client, "INBOX", "Moved")
	bystander := appendTestMessageWithFlags(t, client, "INBOX", "Marked by another client", []string{"\\Seen", "\\Deleted"})

	if err := client.MoveMessages(ctx, []uint32{moved}, "INBOX", "Archive"); err != nil {
		t.Fatalf("MoveMessages: %v", err)
	}

	if got := trace.seen(); !slices.Equal(got, []string{"COPY", "STORE \\Deleted", "UID EXPUNGE"}) {
		t.Errorf("the server was sent %v, want COPY, STORE \\Deleted, UID EXPUNGE", got)
	}
	if got := existing(t, client, "INBOX", moved, bystander); !slices.Equal(got, []uint32{bystander}) {
		t.Errorf("INBOX holds %v after the move, want only the bystander %d", got, bystander)
	}
	archived, err := client.ListEnvelopes(ctx, "Archive", 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got := subjectsOf(archived); !slices.Equal(got, []string{"Moved"}) {
		t.Errorf("Archive holds %v, want [Moved]", got)
	}
}

// With neither MOVE nor UID EXPUNGE there is no way to remove the originals
// without expunging everything else marked \Deleted in the folder, so the
// move is refused before anything is sent.
func TestMoveMessages_WithoutUIDPlusIsRefusedUntouched(t *testing.T) {
	trace := &commandTrace{}
	client, _ := newTestIMAPClientWithHooks(t, AccountConfig{}, testimap.Hooks{
		Caps:  capsBare,
		Trace: trace.record,
	})
	ctx := context.Background()
	if err := client.CreateFolder(ctx, "Archive"); err != nil {
		t.Fatal(err)
	}
	uid := appendTestMessage(t, client, "INBOX", "Stays")

	err := client.MoveMessages(ctx, []uint32{uid}, "INBOX", "Archive")
	if !errors.Is(err, ErrUnsupported) {
		t.Fatalf("MoveMessages error = %v, want ErrUnsupported", err)
	}
	if got := trace.seen(); len(got) != 0 {
		t.Errorf("the server was sent %v before the move was refused", got)
	}
	if got := existing(t, client, "INBOX", uid); len(got) != 1 {
		t.Errorf("the message is gone from INBOX")
	}
}

// The ordinary case still uses the server's own MOVE.
func TestMoveMessages_UsesMoveWhenTheServerHasIt(t *testing.T) {
	trace := &commandTrace{}
	client, _ := newTestIMAPClientWithHooks(t, AccountConfig{}, testimap.Hooks{Trace: trace.record})
	ctx := context.Background()
	if err := client.CreateFolder(ctx, "Archive"); err != nil {
		t.Fatal(err)
	}
	uid := appendTestMessage(t, client, "INBOX", "Moved")

	if err := client.MoveMessages(ctx, []uint32{uid}, "INBOX", "Archive"); err != nil {
		t.Fatalf("MoveMessages: %v", err)
	}
	if got := trace.seen(); !slices.Equal(got, []string{"MOVE"}) {
		t.Errorf("the server was sent %v, want MOVE", got)
	}
}

// Permanent deletion needs UID EXPUNGE. Asking a server that lacks it used to
// mark the message \Deleted first and fail afterwards, leaving it to vanish
// the next time any client expunged the folder.
func TestDeleteMessages_WithoutUIDPlusMarksNothing(t *testing.T) {
	trace := &commandTrace{}
	client, _ := newTestIMAPClientWithHooks(t, AccountConfig{}, testimap.Hooks{
		Caps:  capsBare,
		Trace: trace.record,
	})
	ctx := context.Background()
	uid := appendTestMessage(t, client, "INBOX", "Stays")

	err := client.DeleteMessages(ctx, "INBOX", []uint32{uid})
	if !errors.Is(err, ErrUnsupported) {
		t.Fatalf("DeleteMessages error = %v, want ErrUnsupported", err)
	}
	if got := trace.seen(); len(got) != 0 {
		t.Errorf("the server was sent %v before the delete was refused", got)
	}
	if flags := flagsOf(t, client, "INBOX", uid); slices.Contains(flags, "\\Deleted") {
		t.Errorf("the message is marked \\Deleted: %v", flags)
	}
}
