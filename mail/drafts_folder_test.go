package mail

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapserver/imapmemserver"

	"github.com/lgforsberg/bifrost/internal/testimap"
)

// everyTime is more LIST commands than any one test sends.
const everyTime = 1000

// twoDraftsFolders is an account whose drafts live in "Utkast", with an
// ordinary folder called "Drafts" beside it. Each folder holds one message,
// and both messages have UID 1. The number stored in listFails is how many
// of the next LIST commands the server refuses.
func twoDraftsFolders(t *testing.T) (client *IMAPClient, user *imapmemserver.User, listFails *atomic.Int32) {
	t.Helper()
	listFails = &atomic.Int32{}
	client, user = newTestIMAPClientWithHooks(t, AccountConfig{}, testimap.Hooks{
		Listing: []imap.ListData{
			{Mailbox: "INBOX", Delim: '/'},
			{Mailbox: "Utkast", Delim: '/', Attrs: []imap.MailboxAttr{imap.MailboxAttrDrafts}},
			{Mailbox: "Drafts", Delim: '/'},
			{Mailbox: "Sent", Delim: '/', Attrs: []imap.MailboxAttr{imap.MailboxAttrSent}},
			{Mailbox: "Trash", Delim: '/', Attrs: []imap.MailboxAttr{imap.MailboxAttrTrash}},
		},
		RefuseList: func() bool { return listFails.Add(-1) >= 0 },
	})
	for _, name := range []string{"Utkast", "Drafts", "Sent", "Trash"} {
		if err := user.Create(name, nil); err != nil {
			t.Fatalf("creating %s: %v", name, err)
		}
	}
	for folder, subject := range map[string]string{"Utkast": "The real draft", "Drafts": "Something else"} {
		raw := "From: " + testIMAPUser + "\r\nTo: bob@example.com\r\nSubject: " + subject + "\r\n\r\nText\r\n"
		if uid := appendRawTestMessage(t, client, folder, raw, []string{"\\Draft"}); uid != 1 {
			t.Fatalf("message in %s got UID %d, want 1", folder, uid)
		}
	}
	return client, user, listFails
}

// When the server cannot say which folder holds the drafts, sending stops.
// Guessing "Drafts" would send, and then remove, whatever has that UID in a
// folder that is not the drafts folder at all.
func TestSendDraft_AFailedListIsNotAReasonToGuess(t *testing.T) {
	smtpSrv := newTestSMTPServer(t, smtpFailures{})
	client, _, listFails := twoDraftsFolders(t)
	listFails.Store(everyTime)

	_, err := SendDraft(context.Background(), smtpAccount(smtpSrv), client, 1, discardLogger())
	if err == nil {
		t.Fatal("SendDraft went ahead without knowing where the drafts are")
	}
	if errors.Is(err, ErrNotFound) {
		t.Errorf("error %v reads as a missing draft, not as a failed lookup", err)
	}

	smtpSrv.mu.Lock()
	delivered := smtpSrv.data
	smtpSrv.mu.Unlock()
	if delivered != nil {
		t.Errorf("delivered:\n%s", delivered)
	}
	for _, folder := range []string{"Utkast", "Drafts"} {
		if left := existing(t, client, folder, 1); len(left) != 1 {
			t.Errorf("the message in %s is gone", folder)
		}
	}
}

// A caller that has already found the drafts folder, and shown or approved
// the draft there, sends from that folder and no other.
func TestSendDraftWithOptions_SendsFromTheFolderItIsGiven(t *testing.T) {
	smtpSrv := newTestSMTPServer(t, smtpFailures{})
	client, _, listFails := twoDraftsFolders(t)
	ctx := context.Background()

	folder, err := client.DraftsFolder(ctx)
	if err != nil || folder != "Utkast" {
		t.Fatalf("DraftsFolder = %q, %v; want Utkast", folder, err)
	}
	listFails.Store(everyTime)

	_, err = SendDraftWithOptions(ctx, smtpAccount(smtpSrv), client, 1,
		SendDraftOptions{Folder: folder}, discardLogger())
	if err != nil {
		t.Fatalf("SendDraftWithOptions: %v", err)
	}

	smtpSrv.mu.Lock()
	delivered := string(smtpSrv.data)
	smtpSrv.mu.Unlock()
	if !strings.Contains(delivered, "Subject: The real draft") {
		t.Errorf("delivered:\n%s", delivered)
	}
	if left := existing(t, client, "Utkast", 1); len(left) != 0 {
		t.Error("the draft is still in Utkast")
	}
	if left := existing(t, client, "Drafts", 1); len(left) != 1 {
		t.Error("the message in Drafts is gone")
	}
}

// The conventional name is for a server that names no drafts folder, and
// only for that.
func TestDraftsFolder(t *testing.T) {
	t.Run("nothing advertised", func(t *testing.T) {
		client, _ := newTestIMAPClient(t, AccountConfig{})
		folder, err := client.DraftsFolder(context.Background())
		if err != nil || folder != "Drafts" {
			t.Errorf("DraftsFolder = %q, %v; want Drafts", folder, err)
		}
	})
	t.Run("list fails", func(t *testing.T) {
		client, _, listFails := twoDraftsFolders(t)
		listFails.Store(everyTime)
		folder, err := client.DraftsFolder(context.Background())
		if err == nil {
			t.Errorf("DraftsFolder = %q with no error", folder)
		}
	})
}

// Saving a draft and deleting to Trash find their folder the same way, and
// stop the same way. One refused LIST is enough: the next one succeeding
// must not turn the guess into a folder to file in.
func TestSaveDraft_AFailedListIsNotAReasonToGuess(t *testing.T) {
	client, _, listFails := twoDraftsFolders(t)
	ctx := context.Background()

	listFails.Store(1)
	if uid, err := SaveDraft(ctx, client, testSendOptions("New draft")); err == nil {
		t.Errorf("SaveDraft went ahead without knowing where the drafts are, and saved uid %d", uid)
	}
	listFails.Store(1)
	if to, err := TrashMessages(ctx, client, "Utkast", []uint32{1}); err == nil {
		t.Errorf("TrashMessages went ahead without knowing where the trash is, and moved to %q", to)
	}

	listFails.Store(0)
	for folder, want := range map[string]int{"Utkast": 1, "Drafts": 1, "Trash": 0} {
		page, err := client.ListEnvelopes(ctx, folder, 10, 0)
		if err != nil {
			t.Fatalf("ListEnvelopes(%s): %v", folder, err)
		}
		if len(page) != want {
			t.Errorf("%s holds %d messages, want %d: %v", folder, len(page), want, subjectsOf(page))
		}
	}
}
