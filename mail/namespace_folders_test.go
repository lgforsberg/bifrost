package mail

import (
	"context"
	"slices"
	"testing"

	"github.com/emersion/go-imap/v2"

	"github.com/lgforsberg/bifrost/internal/testimap"
)

// Some servers keep all of a person's folders under the inbox: INBOX.Sent,
// INBOX.Trash. On one that also marks none of them with what it is for, the
// conventional names have to be looked for there too.
func TestFindSpecialFolder_LooksForConventionalNamesUnderTheInbox(t *testing.T) {
	client, _ := newTestIMAPClientWithHooks(t, AccountConfig{}, testimap.Hooks{
		Listing: []imap.ListData{
			{Mailbox: "INBOX", Delim: '.'},
			{Mailbox: "INBOX.Sent", Delim: '.'},
			{Mailbox: "INBOX.Trash", Delim: '.'},
			{Mailbox: "INBOX.Drafts", Delim: '.'},
			{Mailbox: "INBOX.Junk Mail", Delim: '.'},
			{Mailbox: "INBOX.Projects.Archive", Delim: '.'},
		},
	})

	for attr, want := range map[string]string{
		"\\Sent":   "INBOX.Sent",
		"\\Trash":  "INBOX.Trash",
		"\\Drafts": "INBOX.Drafts",
		"\\Junk":   "INBOX.Junk Mail",
	} {
		got, err := client.FindSpecialFolder(context.Background(), attr)
		if err != nil {
			t.Errorf("FindSpecialFolder(%s): %v", attr, err)
			continue
		}
		if got != want {
			t.Errorf("%s resolved to %q, want %q", attr, got, want)
		}
	}

	// A folder further down that happens to have the name is not it.
	if got, err := client.FindSpecialFolder(context.Background(), "\\Archive"); err == nil {
		t.Errorf("\\Archive resolved to %q, want it not found", got)
	}
}

// A folder at the top level is preferred to one of the same name under the
// inbox, which is somebody's own subfolder there.
func TestFindSpecialFolder_PrefersTheTopLevel(t *testing.T) {
	client, _ := newTestIMAPClientWithHooks(t, AccountConfig{}, testimap.Hooks{
		Listing: []imap.ListData{
			{Mailbox: "INBOX", Delim: '/'},
			{Mailbox: "INBOX/Trash", Delim: '/'},
			{Mailbox: "Trash", Delim: '/'},
		},
	})
	got, err := client.FindSpecialFolder(context.Background(), "\\Trash")
	if err != nil || got != "Trash" {
		t.Errorf("\\Trash resolved to %q (error %v), want Trash", got, err)
	}
}

// When there is no Trash yet it is created where this server keeps folders,
// not beside the inbox, where such a server refuses it or shows it to nobody.
func TestTrashMessages_CreatesTrashUnderTheNamespacePrefix(t *testing.T) {
	cases := map[string]testimap.Hooks{
		// The server says where personal folders go.
		"told by NAMESPACE": {
			Namespace: &imap.NamespaceData{
				Personal: []imap.NamespaceDescriptor{{Prefix: "INBOX/", Delim: '/'}},
			},
		},
		// It does not, and every folder it has is under the inbox.
		"read from the listing": {
			Caps: imap.CapSet{imap.CapIMAP4rev1: {}, imap.CapUIDPlus: {}, imap.CapMove: {}},
		},
	}
	for name, hooks := range cases {
		t.Run(name, func(t *testing.T) {
			client, user := newTestIMAPClientWithHooks(t, AccountConfig{}, hooks)
			ctx := context.Background()
			if err := user.Create("INBOX/Projects", nil); err != nil {
				t.Fatal(err)
			}
			uid := appendTestMessage(t, client, "INBOX", "Bin me")

			movedTo, err := TrashMessages(ctx, client, "INBOX", []uint32{uid})
			if err != nil {
				t.Fatalf("TrashMessages: %v", err)
			}
			if movedTo != "INBOX/Trash" {
				t.Errorf("moved to %q, want INBOX/Trash", movedTo)
			}
			folders := folderNames(t, client)
			if !slices.Contains(folders, "INBOX/Trash") || slices.Contains(folders, "Trash") {
				t.Errorf("folders are %v, want INBOX/Trash and no Trash beside the inbox", folders)
			}
			if page, err := client.ListEnvelopePage(ctx, "INBOX/Trash", 10, 0); err != nil || page.Total != 1 {
				t.Errorf("INBOX/Trash holds %d messages (error %v), want the one", page.Total, err)
			}
		})
	}
}

// The same for drafts: the name handed out for a server with no drafts folder
// yet is one that server will accept.
func TestDraftsFolder_FallsBackUnderTheNamespacePrefix(t *testing.T) {
	client, _ := newTestIMAPClientWithHooks(t, AccountConfig{}, testimap.Hooks{
		Namespace: &imap.NamespaceData{
			Personal: []imap.NamespaceDescriptor{{Prefix: "INBOX/", Delim: '/'}},
		},
	})
	got, err := client.DraftsFolder(context.Background())
	if err != nil || got != "INBOX/Drafts" {
		t.Errorf("DraftsFolder = %q (error %v), want INBOX/Drafts", got, err)
	}
}

// With no folders named, a thread is looked for in the inbox and in the Sent
// folder, whatever this account calls it. A folder literally named "Sent" is
// only one of the possibilities, and the replies one wrote are half the
// conversation.
func TestFetchThread_DefaultFoldersIncludeTheSentFolderByItsRealName(t *testing.T) {
	client, user := newTestIMAPClientWithHooks(t, AccountConfig{}, testimap.Hooks{
		Listing: []imap.ListData{
			{Mailbox: "INBOX", Delim: '/'},
			{Mailbox: "Skickat", Delim: '/', Attrs: []imap.MailboxAttr{imap.MailboxAttrSent}},
		},
	})
	ctx := context.Background()
	if err := user.Create("Skickat", nil); err != nil {
		t.Fatal(err)
	}

	uid := appendRawTestMessage(t, client, "INBOX", threadMessage("one", "", "Proposal", 9), []string{"\\Seen"})
	appendRawTestMessage(t, client, "Skickat", threadMessage("two", "one", "Re: Proposal", 10), []string{"\\Seen"})

	thread, err := client.FetchThreadWithOptions(ctx, nil, uid, ThreadOptions{})
	if err != nil {
		t.Fatalf("FetchThreadWithOptions: %v", err)
	}
	if got := subjectsOfMessages(thread.Messages); !slices.Equal(got, []string{"Proposal", "Re: Proposal"}) {
		t.Errorf("thread is %v, want the message and the reply from Skickat", got)
	}
	if len(thread.Warnings) != 0 {
		t.Errorf("warnings: %v", thread.Warnings)
	}
}

// The configured Sent folder counts as its real name too.
func TestFetchThread_DefaultFoldersUseTheConfiguredSentFolder(t *testing.T) {
	client, user := newTestIMAPClient(t, AccountConfig{SentFolder: "Outbox Copies"})
	ctx := context.Background()
	if err := user.Create("Outbox Copies", nil); err != nil {
		t.Fatal(err)
	}

	uid := appendRawTestMessage(t, client, "INBOX", threadMessage("one", "", "Proposal", 9), []string{"\\Seen"})
	appendRawTestMessage(t, client, "Outbox Copies", threadMessage("two", "one", "Re: Proposal", 10), []string{"\\Seen"})

	thread, err := client.FetchThreadWithOptions(ctx, nil, uid, ThreadOptions{})
	if err != nil {
		t.Fatalf("FetchThreadWithOptions: %v", err)
	}
	if got := subjectsOfMessages(thread.Messages); len(got) != 2 {
		t.Errorf("thread is %v, want both messages", got)
	}
}
