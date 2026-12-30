package mail

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/emersion/go-imap/v2"

	"github.com/lgforsberg/bifrost/internal/testimap"
)

func warningsMention(warnings []string, want string) bool {
	for _, w := range warnings {
		if strings.Contains(w, want) {
			return true
		}
	}
	return false
}

// A walk that is interrupted has not found the thread, and saying nothing
// would pass off whatever it had by then as the whole conversation.
func TestFetchThread_CancelledIsAnError(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	client, _ := newTestIMAPClientWithHooks(t, AccountConfig{}, testimap.Hooks{
		OnSearch: func(string) error {
			cancel()
			return nil
		},
	})

	uid := appendRawTestMessage(t, client, "INBOX", threadMessage("one", "", "Proposal", 9), []string{"\\Seen"})
	appendRawTestMessage(t, client, "INBOX", threadMessage("two", "one", "Re: Proposal", 10), []string{"\\Seen"})

	thread, err := client.FetchThread(ctx, []string{"INBOX"}, uid)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("FetchThread returned %v messages and error %v, want context.Canceled", subjectsOfMessages(thread), err)
	}
}

// A folder that was asked for and could not be searched is said, since the
// replies may be exactly there.
func TestFetchThreadWithOptions_SaysWhichFolderItCouldNotSearch(t *testing.T) {
	client, _ := newTestIMAPClient(t, AccountConfig{})
	ctx := context.Background()

	uid := appendRawTestMessage(t, client, "INBOX", threadMessage("one", "", "Proposal", 9), []string{"\\Seen"})
	appendRawTestMessage(t, client, "INBOX", threadMessage("two", "one", "Re: Proposal", 10), []string{"\\Seen"})

	thread, err := client.FetchThreadWithOptions(ctx, []string{"INBOX", "Sent Mail"}, uid, ThreadOptions{})
	if err != nil {
		t.Fatalf("FetchThreadWithOptions: %v", err)
	}
	if len(thread.Messages) != 2 {
		t.Errorf("thread has %v, want both messages from INBOX", subjectsOfMessages(thread.Messages))
	}
	if !warningsMention(thread.Warnings, "Sent Mail") {
		t.Errorf("warnings %q do not name the folder that could not be searched", thread.Warnings)
	}
}

func TestFetchThreadWithOptions_SaysWhenASearchFailed(t *testing.T) {
	client, _ := newTestIMAPClientWithHooks(t, AccountConfig{}, testimap.Hooks{
		OnSearch: func(mailbox string) error {
			if mailbox == "Sent" {
				return &imap.Error{Type: imap.StatusResponseTypeNo, Text: "Temporary failure"}
			}
			return nil
		},
	})
	ctx := context.Background()
	if err := client.CreateFolder(ctx, "Sent"); err != nil {
		t.Fatal(err)
	}

	uid := appendRawTestMessage(t, client, "INBOX", threadMessage("one", "", "Proposal", 9), []string{"\\Seen"})
	appendRawTestMessage(t, client, "Sent", threadMessage("two", "one", "Re: Proposal", 10), []string{"\\Seen"})
	appendRawTestMessage(t, client, "INBOX", threadMessage("three", "one", "Re: Proposal (3)", 11), []string{"\\Seen"})

	thread, err := client.FetchThreadWithOptions(ctx, []string{"INBOX", "Sent"}, uid, ThreadOptions{})
	if err != nil {
		t.Fatalf("FetchThreadWithOptions: %v", err)
	}
	if got := subjectsOfMessages(thread.Messages); len(got) != 2 {
		t.Errorf("thread has %v, want the two messages in INBOX", got)
	}
	if !warningsMention(thread.Warnings, "Sent") {
		t.Errorf("warnings %q do not say that Sent could not be searched", thread.Warnings)
	}
}

// A complete thread carries no warnings.
func TestFetchThreadWithOptions_NoWarningsWhenComplete(t *testing.T) {
	client, _ := newTestIMAPClient(t, AccountConfig{})
	ctx := context.Background()

	uid := appendRawTestMessage(t, client, "INBOX", threadMessage("one", "", "Proposal", 9), []string{"\\Seen"})
	appendRawTestMessage(t, client, "INBOX", threadMessage("two", "one", "Re: Proposal", 10), []string{"\\Seen"})

	// No folders named: the defaults, one of which does not exist here.
	thread, err := client.FetchThreadWithOptions(ctx, nil, uid, ThreadOptions{})
	if err != nil {
		t.Fatalf("FetchThreadWithOptions: %v", err)
	}
	if len(thread.Messages) != 2 || len(thread.Warnings) != 0 {
		t.Errorf("thread has %v and warnings %q, want two messages and none", subjectsOfMessages(thread.Messages), thread.Warnings)
	}
}

// longReferences is a message that names n earlier messages, none of which
// exist: what a sender who wants the search to run long would write.
func longReferences(n int) string {
	var refs strings.Builder
	for i := 0; i < n; i++ {
		fmt.Fprintf(&refs, " <forged-%d@elsewhere.example>", i)
	}
	return "From: mallory@example.com\r\nTo: " + testIMAPUser + "\r\nSubject: Long\r\n" +
		"Message-ID: <long@example.com>\r\nDate: Mon, 01 Jun 2026 09:00:00 +0000\r\n" +
		"References:" + refs.String() + "\r\n\r\nBody.\r\n"
}

// The number of searches is bounded by what the caller allows, however many
// identifiers a message names, and running out is reported.
func TestFetchThreadWithOptions_StopsAtTheSearchBudget(t *testing.T) {
	var searches atomic.Int64
	client, _ := newTestIMAPClientWithHooks(t, AccountConfig{}, testimap.Hooks{
		OnSearch: func(string) error {
			searches.Add(1)
			return nil
		},
	})
	ctx := context.Background()

	uid := appendRawTestMessage(t, client, "INBOX", longReferences(40), []string{"\\Seen"})

	thread, err := client.FetchThreadWithOptions(ctx, []string{"INBOX"}, uid, ThreadOptions{MaxSearches: 30})
	if err != nil {
		t.Fatalf("FetchThreadWithOptions: %v", err)
	}
	if n := searches.Load(); n > 30 {
		t.Errorf("%d searches were made, want at most the 30 allowed", n)
	}
	if !warningsMention(thread.Warnings, "30 searches") {
		t.Errorf("warnings %q do not say the search stopped early", thread.Warnings)
	}
	if len(thread.Messages) != 1 {
		t.Errorf("thread has %d messages, want the one asked about", len(thread.Messages))
	}
}

// With the defaults, a message naming hundreds of ancestors does not cost
// hundreds of identifiers' worth of searches: the ones nearest either end of
// its list are followed, and the thread says that the rest were not.
func TestFetchThreadWithOptions_FollowsABoundedNumberOfReferences(t *testing.T) {
	var searches atomic.Int64
	client, _ := newTestIMAPClientWithHooks(t, AccountConfig{}, testimap.Hooks{
		OnSearch: func(string) error {
			searches.Add(1)
			return nil
		},
	})
	ctx := context.Background()

	uid := appendRawTestMessage(t, client, "INBOX", longReferences(400), []string{"\\Seen"})

	thread, err := client.FetchThreadWithOptions(ctx, []string{"INBOX"}, uid, ThreadOptions{})
	if err != nil {
		t.Fatalf("FetchThreadWithOptions: %v", err)
	}
	// Three searches for each identifier followed: the message's own and
	// at most fifty of those it names.
	if n := searches.Load(); n > 3*51 {
		t.Errorf("%d searches were made for one message, want at most %d", n, 3*51)
	}
	if !warningsMention(thread.Warnings, "earlier messages") {
		t.Errorf("warnings %q do not say that part of the list was not followed", thread.Warnings)
	}
}

func TestFetchThreadWithOptions_SaysWhenThereAreMoreMessagesThanAllowed(t *testing.T) {
	client, _ := newTestIMAPClient(t, AccountConfig{})
	ctx := context.Background()

	uid := appendRawTestMessage(t, client, "INBOX", threadMessage("one", "", "Proposal", 9), []string{"\\Seen"})
	for i, id := range []string{"two", "three", "four", "five"} {
		appendRawTestMessage(t, client, "INBOX", threadMessage(id, "one", "Re: Proposal "+id, 10+i), []string{"\\Seen"})
	}

	thread, err := client.FetchThreadWithOptions(ctx, []string{"INBOX"}, uid, ThreadOptions{MaxMessages: 3})
	if err != nil {
		t.Fatalf("FetchThreadWithOptions: %v", err)
	}
	if len(thread.Messages) != 3 {
		t.Errorf("thread has %d messages, want the 3 allowed", len(thread.Messages))
	}
	if !warningsMention(thread.Warnings, "3 messages") {
		t.Errorf("warnings %q do not say the thread was cut short", thread.Warnings)
	}

	// Exactly as many as allowed is the whole thread, and says nothing.
	whole, err := client.FetchThreadWithOptions(ctx, []string{"INBOX"}, uid, ThreadOptions{MaxMessages: 5})
	if err != nil {
		t.Fatalf("FetchThreadWithOptions: %v", err)
	}
	if len(whole.Messages) != 5 || len(whole.Warnings) != 0 {
		t.Errorf("thread has %d messages and warnings %q, want 5 and none", len(whole.Messages), whole.Warnings)
	}
}

// attachmentMessage is a thread member carrying a file of the given size.
func attachmentMessage(id, parent string, hour, size int) string {
	headers := "From: alice@example.com\r\nTo: " + testIMAPUser + "\r\nSubject: With a file " + id + "\r\n" +
		"Message-ID: <" + id + "@example.com>\r\n" +
		fmt.Sprintf("Date: Mon, 01 Jun 2026 %02d:00:00 +0000\r\n", hour)
	if parent != "" {
		headers += "In-Reply-To: <" + parent + "@example.com>\r\nReferences: <" + parent + "@example.com>\r\n"
	}
	return headers + "MIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=XX\r\n\r\n" +
		"--XX\r\nContent-Type: text/plain\r\n\r\nSee attached.\r\n" +
		"--XX\r\nContent-Type: application/octet-stream\r\nContent-Disposition: attachment; filename=\"data.bin\"\r\n\r\n" +
		string(bytes.Repeat([]byte("x"), size)) + "\r\n--XX--\r\n"
}

// What a thread may weigh in total is bounded, and attachment bytes nobody
// asked for are let go of message by message, not after the whole thread
// has been read into memory.
func TestFetchThreadWithOptions_BoundsTheBytesItReads(t *testing.T) {
	client, _ := newTestIMAPClient(t, AccountConfig{})
	ctx := context.Background()

	const size = 40 << 10
	uid := appendRawTestMessage(t, client, "INBOX", attachmentMessage("one", "", 9, size), []string{"\\Seen"})
	appendRawTestMessage(t, client, "INBOX", attachmentMessage("two", "one", 10, size), []string{"\\Seen"})
	appendRawTestMessage(t, client, "INBOX", attachmentMessage("three", "one", 11, size), []string{"\\Seen"})

	thread, err := client.FetchThreadWithOptions(ctx, []string{"INBOX"}, uid, ThreadOptions{
		MaxBytes:           100 << 10,
		DropAttachmentData: true,
	})
	if err != nil {
		t.Fatalf("FetchThreadWithOptions: %v", err)
	}
	if len(thread.Messages) != 2 {
		t.Errorf("thread has %d messages, want the 2 that fit in 100 KB", len(thread.Messages))
	}
	if !warningsMention(thread.Warnings, "left out") {
		t.Errorf("warnings %q do not say that a message was left out", thread.Warnings)
	}
	for _, msg := range thread.Messages {
		if len(msg.Attachments) != 1 {
			t.Fatalf("%q has %d attachments, want 1", msg.Subject, len(msg.Attachments))
		}
		if att := msg.Attachments[0]; att.Data != nil || att.Size < size {
			t.Errorf("%q: attachment has %d bytes of data and size %d, want no data and the size kept", msg.Subject, len(att.Data), att.Size)
		}
	}

	// Without the option the bytes are there, as before.
	full, err := client.FetchThreadWithOptions(ctx, []string{"INBOX"}, uid, ThreadOptions{})
	if err != nil {
		t.Fatalf("FetchThreadWithOptions: %v", err)
	}
	if len(full.Messages) != 3 || len(full.Warnings) != 0 || len(full.Messages[0].Attachments[0].Data) < size {
		t.Errorf("unbounded fetch: %d messages, warnings %q", len(full.Messages), full.Warnings)
	}
}
