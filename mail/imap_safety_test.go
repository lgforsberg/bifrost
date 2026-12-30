package mail

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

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

// UID 0 names no message, and the wire encoding of a UID set writes it as
// "*", the newest message in the folder. Every call that takes a UID has to
// refuse it before a command is built.
func TestUIDZero_IsRefusedBeforeAnythingIsSent(t *testing.T) {
	trace := &commandTrace{}
	client, _ := newTestIMAPClientWithHooks(t, AccountConfig{}, testimap.Hooks{Trace: trace.record})
	ctx := context.Background()
	if err := client.CreateFolder(ctx, "Archive"); err != nil {
		t.Fatal(err)
	}
	newest := appendTestMessageWithFlags(t, client, "INBOX", "Newest", nil)

	calls := map[string]func() error{
		"DeleteMessages":  func() error { return client.DeleteMessages(ctx, "INBOX", []uint32{0}) },
		"DeleteMessage":   func() error { return client.DeleteMessage(ctx, "INBOX", 0) },
		"MoveMessages":    func() error { return client.MoveMessages(ctx, []uint32{newest, 0}, "INBOX", "Archive") },
		"MarkReadBatch":   func() error { return client.MarkReadBatch(ctx, "INBOX", []uint32{0}) },
		"MarkUnreadBatch": func() error { return client.MarkUnreadBatch(ctx, "INBOX", []uint32{0}) },
		"FlagBatch":       func() error { return client.FlagBatch(ctx, "INBOX", []uint32{0}) },
		"AddKeyword":      func() error { return client.AddKeyword(ctx, "INBOX", []uint32{0}, "$Label") },
		"RemoveKeyword":   func() error { return client.RemoveKeyword(ctx, "INBOX", []uint32{0}, "$Label") },
		"FetchFlags":      func() error { _, err := client.FetchFlags(ctx, "INBOX", 0); return err },
		"MessageSize":     func() error { _, err := client.MessageSize(ctx, "INBOX", 0); return err },
		"FetchMessage":    func() error { _, err := client.FetchMessage(ctx, "INBOX", 0, true); return err },
		"FetchRaw":        func() error { _, err := client.FetchRaw(ctx, "INBOX", 0, true); return err },
		"CheckUIDsExist":  func() error { _, err := client.CheckUIDsExist(ctx, "INBOX", []uint32{0}); return err },
		"TrashMessages":   func() error { _, err := TrashMessages(ctx, client, "INBOX", []uint32{0}); return err },
		"Archive":         func() error { return Archive(ctx, client, "INBOX", []uint32{0}) },
	}
	for name, call := range calls {
		if err := call(); !errors.Is(err, ErrInvalidUID) {
			t.Errorf("%s with UID 0: error = %v, want ErrInvalidUID", name, err)
		}
	}

	if got := trace.seen(); len(got) != 0 {
		t.Errorf("the server was sent %v", got)
	}
	if got := existing(t, client, "INBOX", newest); len(got) != 1 {
		t.Fatal("the newest message is gone")
	}
	if flags := flagsOf(t, client, "INBOX", newest); len(flags) != 0 {
		t.Errorf("the newest message was touched: flags %v", flags)
	}
}

// A server without UIDPLUS files the message and does not say where.
// AppendMessage reports that as UID 0, which callers must read as "unknown".
func TestAppendMessage_WithoutAppendUIDReportsZero(t *testing.T) {
	client, _ := newTestIMAPClientWithHooks(t, AccountConfig{}, testimap.Hooks{OmitAppendUID: true})

	uid, err := client.AppendMessage(context.Background(), "INBOX",
		[]byte("Subject: Filed\r\n\r\nBody\r\n"), nil)
	if err != nil {
		t.Fatalf("AppendMessage: %v", err)
	}
	if uid != 0 {
		t.Errorf("uid = %d, want 0 for unknown", uid)
	}
}

// SaveDraft is asked for the UID so the draft can be sent, revised or deleted
// later, so when the server does not volunteer it the draft is looked up by
// the Message-ID it was saved with.
func TestSaveDraft_FindsItsUIDWhenTheServerDoesNotSay(t *testing.T) {
	client, _ := newTestIMAPClientWithHooks(t, AccountConfig{}, testimap.Hooks{OmitAppendUID: true})
	ctx := context.Background()

	if _, err := SaveDraft(ctx, client, testSendOptions("An earlier draft")); err != nil {
		t.Fatalf("SaveDraft: %v", err)
	}
	uid, err := SaveDraft(ctx, client, testSendOptions("The draft"))
	if err != nil {
		t.Fatalf("SaveDraft: %v", err)
	}
	if uid == 0 {
		t.Fatal("SaveDraft returned UID 0 although the draft can be found")
	}

	msg, err := client.FetchMessage(ctx, "Drafts", uid, true)
	if err != nil {
		t.Fatalf("FetchMessage(%d): %v", uid, err)
	}
	if msg.Subject != "The draft" {
		t.Errorf("UID %d is %q, want the draft just saved", uid, msg.Subject)
	}
}

// IMAP folder names are case-sensitive, INBOX aside. A folder the owner
// happens to have called "trash" is not the server's "Trash", and deleting
// from it means moving to Trash like from anywhere else, not expunging.
func TestTrashMessages_AFolderThatOnlyLooksLikeTrashIsNotTrash(t *testing.T) {
	trace := &commandTrace{}
	client, _ := newTestIMAPClientWithHooks(t, AccountConfig{}, testimap.Hooks{
		Listing: []imap.ListData{
			{Mailbox: "INBOX", Delim: '/'},
			{Mailbox: "Trash", Delim: '/', Attrs: []imap.MailboxAttr{imap.MailboxAttrTrash}},
			{Mailbox: "trash", Delim: '/'},
		},
		Trace: trace.record,
	})
	ctx := context.Background()
	for _, name := range []string{"Trash", "trash"} {
		if err := client.CreateFolder(ctx, name); err != nil {
			t.Fatalf("creating %s: %v", name, err)
		}
	}
	uid := appendTestMessage(t, client, "trash", "Recoverable")

	movedTo, err := TrashMessages(ctx, client, "trash", []uint32{uid})
	if err != nil {
		t.Fatalf("TrashMessages: %v", err)
	}
	if movedTo != "Trash" {
		t.Errorf("movedTo = %q, want Trash", movedTo)
	}
	if got := trace.seen(); !slices.Equal(got, []string{"MOVE"}) {
		t.Errorf("the server was sent %v, want only MOVE", got)
	}

	envelopes, err := client.ListEnvelopes(ctx, "Trash", 10, 0)
	if err != nil {
		t.Fatalf("listing Trash: %v", err)
	}
	if got := subjectsOf(envelopes); !slices.Equal(got, []string{"Recoverable"}) {
		t.Errorf("Trash holds %v, want the message that was deleted", got)
	}
}

func TestSameFolder(t *testing.T) {
	for _, tt := range []struct {
		a, b string
		want bool
	}{
		{"Trash", "Trash", true},
		{"Trash", "trash", false},
		{"INBOX", "inbox", true},
		{"Inbox", "INBOX", true},
		{"INBOX/Trash", "inbox/Trash", false},
		{"", "", true},
	} {
		if got := sameFolder(tt.a, tt.b); got != tt.want {
			t.Errorf("sameFolder(%q, %q) = %v, want %v", tt.a, tt.b, got, tt.want)
		}
	}
}

// A server may turn an APPEND down before it has taken the message, for size
// or quota. The command has to be finished on that path too, or the
// connection is left holding its write lock and the next thing to use it,
// closing included, waits for ever.
func TestAppendMessage_ARefusedAppendDoesNotHangTheClient(t *testing.T) {
	srv := testimap.Start(t, testIMAPUser, testIMAPPass, testimap.Hooks{AppendLimit: 1024})
	client := NewIMAPClient(AccountConfig{
		Address:        testIMAPUser,
		Password:       testIMAPPass,
		IMAPHost:       srv.Host,
		IMAPPort:       srv.Port,
		IMAPEncryption: "none",
	}, discardLogger())
	ctx := context.Background()
	if err := client.Connect(ctx); err != nil {
		t.Fatalf("connecting to the test server: %v", err)
	}
	// Closed below, inside the time limit, and not in a cleanup: a cleanup
	// that waits on the stuck lock would hang the test it is cleaning up.

	// Larger than the limit, and larger than a client may send without first
	// being asked to, so the refusal arrives in place of the go-ahead.
	big := "Subject: Too big\r\n\r\n" + strings.Repeat("x", 8192) + "\r\n"

	appendErr := make(chan error, 1)
	closed := make(chan struct{})
	go func() {
		_, err := client.AppendMessage(ctx, "INBOX", []byte(big), nil)
		appendErr <- err
		// Closing logs out first, which is a command like any other and
		// has to take the lock APPEND held.
		_ = client.Close()
		close(closed)
	}()

	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("the client hung after a refused APPEND")
	}

	err := <-appendErr
	if err == nil {
		t.Fatal("AppendMessage succeeded although the server refused the message")
	}
	// The caller is told what the server said, not that a write failed.
	var refusal *imap.Error
	if !errors.As(err, &refusal) || refusal.Code != imap.ResponseCodeTooBig {
		t.Errorf("error = %v, want the server's refusal", err)
	}
}

// Headers arrive from the server still in their encoded-word form, and the
// client decodes them. Mail from older Windows and Western European systems
// uses charsets the standard library does not know, and without help the
// subject and sender of such mail were shown raw.
//
// The test server is more helpful than a real one: it decodes headers itself
// before building the envelope. So the words here are wrapped once more, in
// UTF-8, and what the server sends after its own decoding is the windows-1252
// and ISO-8859-15 encoded words a real server would have passed through.
func TestListEnvelopes_DecodesLegacyCharsets(t *testing.T) {
	client, _ := newTestIMAPClient(t, AccountConfig{})
	ctx := context.Background()

	onTheWire := func(encodedWord string) string {
		escaped := strings.NewReplacer("=", "=3D", "?", "=3F", "_", "=5F").Replace(encodedWord)
		return "=?utf-8?Q?" + escaped + "?="
	}
	raw := "From: " + onTheWire("=?ISO-8859-15?Q?J=FCrgen_M=FCller?=") + " <jurgen@example.org>\r\n" +
		"To: " + testIMAPUser + "\r\n" +
		"Subject: " + onTheWire("=?windows-1252?Q?Caf=E9_=96_=8010?=") + "\r\n" +
		"\r\nBody\r\n"
	appendRawTestMessage(t, client, "INBOX", raw, nil)

	envelopes, err := client.ListEnvelopes(ctx, "INBOX", 10, 0)
	if err != nil {
		t.Fatalf("ListEnvelopes: %v", err)
	}
	if len(envelopes) != 1 {
		t.Fatalf("listed %d messages, want 1", len(envelopes))
	}
	if want := "Café – €10"; envelopes[0].Subject != want {
		t.Errorf("subject = %q, want %q", envelopes[0].Subject, want)
	}
	if want := "Jürgen Müller"; envelopes[0].From.Name != want {
		t.Errorf("sender = %q, want %q", envelopes[0].From.Name, want)
	}
}
