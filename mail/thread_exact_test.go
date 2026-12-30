package mail

import (
	"context"
	"slices"
	"testing"
)

// IMAP's header search finds substrings, so looking for one identifier also
// turns up every message whose identifier merely contains it. Those are
// other conversations, and must not be handed back as part of this one.
func TestFetchThread_MatchesIdentifiersExactly(t *testing.T) {
	client, _ := newTestIMAPClient(t, AccountConfig{})
	ctx := context.Background()

	if err := client.CreateFolder(ctx, "Sent"); err != nil {
		t.Fatalf("CreateFolder: %v", err)
	}

	// The conversation asked about: "a" and a reply to it.
	target := appendRawTestMessage(t, client, "INBOX", threadMessage("a", "", "Proposal", 9), []string{"\\Seen"})
	appendRawTestMessage(t, client, "Sent", threadMessage("reply-to-a", "a", "Re: Proposal", 10), []string{"\\Seen"})

	// Another conversation whose identifiers end in the same letters:
	// "ba@example.com" contains "a@example.com". Its root, a reply to the
	// root in another folder, and that reply's own ancestor.
	appendRawTestMessage(t, client, "INBOX", threadMessage("ba", "", "Salaries", 11), []string{"\\Seen"})
	appendRawTestMessage(t, client, "Sent", threadMessage("reply-to-ba", "ba", "Re: Salaries", 12), []string{"\\Seen"})
	appendRawTestMessage(t, client, "INBOX", threadMessage("cba", "reply-to-ba", "Re: Re: Salaries", 13), []string{"\\Seen"})

	thread, err := client.FetchThread(ctx, []string{"INBOX", "Sent"}, target)
	if err != nil {
		t.Fatalf("FetchThread: %v", err)
	}
	want := []string{"Proposal", "Re: Proposal"}
	if got := subjectsOfMessages(thread); !slices.Equal(got, want) {
		t.Errorf("thread reads %v, want %v", got, want)
	}
}

// The same from the other side: asked about the longer identifier, the
// shorter one that it contains is not part of the thread either.
func TestFetchThread_LongerIdentifierDoesNotPullInTheShorter(t *testing.T) {
	client, _ := newTestIMAPClient(t, AccountConfig{})
	ctx := context.Background()

	appendRawTestMessage(t, client, "INBOX", threadMessage("a", "", "Proposal", 9), []string{"\\Seen"})
	appendRawTestMessage(t, client, "INBOX", threadMessage("reply-to-a", "a", "Re: Proposal", 10), []string{"\\Seen"})
	target := appendRawTestMessage(t, client, "INBOX", threadMessage("ba", "", "Salaries", 11), []string{"\\Seen"})
	appendRawTestMessage(t, client, "INBOX", threadMessage("reply-to-ba", "ba", "Re: Salaries", 12), []string{"\\Seen"})

	thread, err := client.FetchThread(ctx, []string{"INBOX"}, target)
	if err != nil {
		t.Fatalf("FetchThread: %v", err)
	}
	want := []string{"Salaries", "Re: Salaries"}
	if got := subjectsOfMessages(thread); !slices.Equal(got, want) {
		t.Errorf("thread reads %v, want %v", got, want)
	}
}
