package mail

import (
	"bytes"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
)

// Walks the draft lifecycle without a server: SaveDraft stores a copy that
// keeps the Bcc header, SendDraft parses that copy back and re-composes it.
// The blind recipients have to survive the round trip into the SMTP envelope
// while still never appearing in the delivered bytes.
func TestDraftRoundTrip_PreservesBcc(t *testing.T) {
	draft := SendOptions{
		From:     Address{Address: "alice@example.com"},
		To:       []Address{{Address: "bob@example.com"}},
		Cc:       []Address{{Address: "carol@example.com"}},
		Bcc:      []Address{{Address: "dave@example.com"}},
		Subject:  "Draft with a blind copy",
		TextBody: "Body",
	}

	stored, err := composeMessage(draft, true)
	if err != nil {
		t.Fatalf("composing the stored draft: %v", err)
	}

	parsed, err := ParseMessage(bytes.NewReader(stored))
	if err != nil {
		t.Fatalf("parsing the stored draft: %v", err)
	}
	if len(parsed.Bcc) != 1 || parsed.Bcc[0].Address != "dave@example.com" {
		t.Fatalf("Bcc = %+v, want the blind recipient read back off the draft", parsed.Bcc)
	}

	resend := SendOptions{
		From:     parsed.From,
		To:       parsed.To,
		Cc:       parsed.Cc,
		Bcc:      parsed.Bcc,
		Subject:  parsed.Subject,
		TextBody: parsed.TextBody,
	}

	recipients := collectRecipients(resend)
	if !containsStr(recipients, "dave@example.com") {
		t.Errorf("blind recipient missing from the SMTP envelope: %v", recipients)
	}

	delivered, err := ComposeMessage(resend)
	if err != nil {
		t.Fatalf("composing the delivered message: %v", err)
	}
	if strings.Contains(string(delivered), "dave@example.com") {
		t.Error("blind recipient disclosed in the delivered message")
	}
}

func TestBuildReply_Basic(t *testing.T) {
	acct := AccountConfig{
		Address:     "me@example.com",
		DisplayName: "Me",
	}
	original := &Message{}
	original.From = Address{Name: "Alice", Address: "alice@example.com"}
	original.To = []Address{{Address: "me@example.com"}}
	original.Subject = "Hello"
	original.MessageID = "<123@example.com>"
	original.TextBody = "Original body."

	opts := BuildReply(acct, original, "Thanks!", false, false)

	if opts.Subject != "Re: Hello" {
		t.Errorf("Subject = %q", opts.Subject)
	}
	if len(opts.To) != 1 || opts.To[0].Address != "alice@example.com" {
		t.Errorf("To = %v", opts.To)
	}
	if opts.InReplyTo != "<123@example.com>" {
		t.Errorf("InReplyTo = %q", opts.InReplyTo)
	}
	if opts.TextBody != "Thanks!" {
		t.Errorf("TextBody = %q", opts.TextBody)
	}
}

// A mailing list sends as the poster but sets Reply-To to the list, so a reply
// addressed to From goes to one person instead of the list.
func TestBuildReply_HonorsReplyTo(t *testing.T) {
	acct := AccountConfig{Address: "me@example.com"}
	original := &Message{}
	original.From = Address{Name: "Alice", Address: "alice@example.com"}
	original.ReplyTo = []Address{{Name: "The List", Address: "list@example.com"}}
	original.To = []Address{{Address: "me@example.com"}}
	original.Subject = "Topic"
	original.MessageID = "<t@example.com>"

	opts := BuildReply(acct, original, "Agreed.", false, false)

	if len(opts.To) != 1 {
		t.Fatalf("To has %d recipients, want 1: %v", len(opts.To), opts.To)
	}
	if opts.To[0].Address != "list@example.com" {
		t.Errorf("reply addressed to %q, want the Reply-To address", opts.To[0].Address)
	}
}

func TestBuildReply_HonorsEveryReplyToAddress(t *testing.T) {
	acct := AccountConfig{Address: "me@example.com"}
	original := &Message{}
	original.From = Address{Address: "alice@example.com"}
	original.ReplyTo = []Address{
		{Address: "list@example.com"},
		{Address: "moderator@example.com"},
	}

	opts := BuildReply(acct, original, "Agreed.", false, false)

	got := make([]string, len(opts.To))
	for i, a := range opts.To {
		got[i] = a.Address
	}
	for _, want := range []string{"list@example.com", "moderator@example.com"} {
		if !containsStr(got, want) {
			t.Errorf("%s missing from To %v", want, got)
		}
	}
	if containsStr(got, "alice@example.com") {
		t.Errorf("To %v includes the From address, which Reply-To overrides", got)
	}
}

// Reply-all readily addresses the same person twice, since the sender is
// usually in To as well.
func TestBuildReply_AllDoesNotRepeatARecipient(t *testing.T) {
	acct := AccountConfig{Address: "me@example.com"}
	original := &Message{}
	original.From = Address{Address: "alice@example.com"}
	original.To = []Address{
		{Address: "alice@example.com"},
		{Address: "me@example.com"},
		{Address: "bob@example.com"},
	}
	original.Cc = []Address{{Address: "bob@example.com"}}

	opts := BuildReply(acct, original, "Agreed.", true, false)

	seen := make(map[string]int)
	for _, a := range append(append([]Address{}, opts.To...), opts.Cc...) {
		seen[a.Address]++
	}
	for addr, n := range seen {
		if n > 1 {
			t.Errorf("%s appears %d times across To and Cc", addr, n)
		}
	}
	if seen["me@example.com"] != 0 {
		t.Error("the reply is addressed back to the sender's own account")
	}
}

func TestBuildReply_AllWithSelfExclusion(t *testing.T) {
	acct := AccountConfig{
		Address:     "me@example.com",
		DisplayName: "Me",
	}
	original := &Message{}
	original.From = Address{Address: "alice@example.com"}
	original.To = []Address{
		{Address: "me@example.com"},
		{Address: "bob@example.com"},
	}
	original.Cc = []Address{
		{Address: "me@example.com"},
		{Address: "carol@example.com"},
	}
	original.Subject = "Discussion"
	original.MessageID = "<d@example.com>"

	opts := BuildReply(acct, original, "Agreed.", true, false)

	// To should be [alice, bob] (me excluded)
	toAddrs := make([]string, len(opts.To))
	for i, a := range opts.To {
		toAddrs[i] = a.Address
	}
	if !containsStr(toAddrs, "alice@example.com") {
		t.Error("To missing alice")
	}
	if !containsStr(toAddrs, "bob@example.com") {
		t.Error("To missing bob")
	}
	if containsStr(toAddrs, "me@example.com") {
		t.Error("To should not contain self")
	}

	// Cc should be [carol] (me excluded)
	ccAddrs := make([]string, len(opts.Cc))
	for i, a := range opts.Cc {
		ccAddrs[i] = a.Address
	}
	if !containsStr(ccAddrs, "carol@example.com") {
		t.Error("Cc missing carol")
	}
	if containsStr(ccAddrs, "me@example.com") {
		t.Error("Cc should not contain self")
	}
}

func TestBuildReply_WithQuoting(t *testing.T) {
	acct := AccountConfig{Address: "me@example.com"}
	original := &Message{}
	original.From = Address{Name: "Alice", Address: "alice@example.com"}
	original.Date = time.Date(2025, 6, 15, 10, 0, 0, 0, time.UTC)
	original.Subject = "Hello"
	original.MessageID = "<q@example.com>"
	original.TextBody = "How are you?"

	opts := BuildReply(acct, original, "Good!", false, true)

	if !strings.Contains(opts.TextBody, "Good!") {
		t.Error("missing reply body")
	}
	if !strings.Contains(opts.TextBody, "> How are you?") {
		t.Error("missing quoted text")
	}
	if !strings.Contains(opts.TextBody, "--- Original Message ---") {
		t.Error("missing quote separator")
	}
}

func TestBuildReply_SubjectDedup(t *testing.T) {
	acct := AccountConfig{Address: "me@example.com"}
	original := &Message{}
	original.From = Address{Address: "alice@example.com"}
	original.Subject = "Re: Re: FW: Hello"
	original.MessageID = "<s@example.com>"

	opts := BuildReply(acct, original, "Body", false, false)

	if opts.Subject != "Re: Hello" {
		t.Errorf("Subject = %q, want %q", opts.Subject, "Re: Hello")
	}
}

func TestBuildForward(t *testing.T) {
	acct := AccountConfig{Address: "me@example.com", DisplayName: "Me"}
	original := &Message{}
	original.From = Address{Name: "Alice", Address: "alice@example.com"}
	original.Date = time.Date(2025, 6, 15, 10, 0, 0, 0, time.UTC)
	original.Subject = "Hello"
	original.TextBody = "Original content."
	original.Attachments = []Attachment{
		{Filename: "doc.pdf", Data: []byte("pdf"), ContentType: "application/pdf"},
	}

	to := []Address{{Address: "bob@example.com"}}
	opts := BuildForward(acct, original, to, "FYI")

	if opts.Subject != "Fwd: Hello" {
		t.Errorf("Subject = %q", opts.Subject)
	}
	if len(opts.To) != 1 || opts.To[0].Address != "bob@example.com" {
		t.Errorf("To = %v", opts.To)
	}
	if !strings.Contains(opts.TextBody, "FYI") {
		t.Error("missing forward body")
	}
	if !strings.Contains(opts.TextBody, "> Original content.") {
		t.Error("missing quoted original")
	}
	if len(opts.Attachments) != 1 {
		t.Error("original attachments not carried")
	}
}

func TestCollectRecipients_Empty(t *testing.T) {
	opts := SendOptions{
		From: Address{Address: "me@example.com"},
	}
	recipients := collectRecipients(opts)
	if len(recipients) != 0 {
		t.Errorf("expected empty recipients, got %v", recipients)
	}
}

func TestQuoteBody_HTMLOnly(t *testing.T) {
	original := &Message{}
	original.From = Address{Name: "Alice", Address: "alice@example.com"}
	original.Date = time.Date(2025, 6, 15, 10, 0, 0, 0, time.UTC)
	original.Subject = "HTML only"
	original.HTMLBody = "<p>This is <b>bold</b> text.</p>"

	quoted := QuoteBody(original)
	if !strings.Contains(quoted, "This is bold text.") {
		t.Errorf("QuoteBody should strip HTML tags, got: %q", quoted)
	}
	if strings.Contains(quoted, "<p>") {
		t.Error("QuoteBody should not contain HTML tags")
	}
}

func containsStr(ss []string, s string) bool {
	for _, item := range ss {
		if item == s {
			return true
		}
	}
	return false
}

func addressesOf(list []Address) []string {
	out := make([]string, len(list))
	for i, a := range list {
		out[i] = a.Address
	}
	return out
}

// Mass mail is often addressed "To: undisclosed-recipients:;". IMAP reports
// such a group as marker entries with no host, which are not addresses and
// must not turn up as recipients with nothing in them.
func TestEnvelope_SkipsGroupMarkers(t *testing.T) {
	msg := &imapclient.FetchMessageBuffer{
		UID: 7,
		Envelope: &imap.Envelope{
			Subject: "Newsletter",
			From: []imap.Address{
				{Mailbox: "team"}, // a group opening: "team:"
				{Name: "News", Mailbox: "news", Host: "example.org"},
				{}, // and its close
			},
			To: []imap.Address{
				{Mailbox: "undisclosed-recipients"},
				{},
			},
			Cc: []imap.Address{
				{Mailbox: "friends"},
				{Mailbox: "ann", Host: "example.org"},
				{Mailbox: "bo", Host: "example.org"},
				{},
			},
		},
	}

	env := imapEnvelopeToEnvelope(msg, "INBOX")

	if env.From.Address != "news@example.org" || env.From.Name != "News" {
		t.Errorf("From = %+v, want the first real address", env.From)
	}
	if len(env.To) != 0 {
		t.Errorf("To = %+v, want nothing: the group is empty", env.To)
	}
	if got := addressesOf(env.Cc); !slices.Equal(got, []string{"ann@example.org", "bo@example.org"}) {
		t.Errorf("Cc = %v, want the two members of the group", got)
	}
}

// Whatever reaches a reply by another road, an address with nothing in it is
// not a recipient, and offering one to the SMTP server fails the whole send.
func TestBuildReply_AllIgnoresEmptyAddresses(t *testing.T) {
	acct := AccountConfig{Address: "me@example.com"}
	original := &Message{}
	original.From = Address{Address: "alice@example.com"}
	original.To = []Address{{}, {Address: "  "}}
	original.Cc = []Address{{Address: ""}, {Address: "bob@example.com"}}

	opts := BuildReply(acct, original, "Thanks.", true, false)

	if got := addressesOf(opts.To); !slices.Equal(got, []string{"alice@example.com"}) {
		t.Errorf("To = %q, want only alice", got)
	}
	if got := addressesOf(opts.Cc); !slices.Equal(got, []string{"bob@example.com"}) {
		t.Errorf("Cc = %q, want only bob", got)
	}
	if got := collectRecipients(opts); !slices.Equal(got, []string{"alice@example.com", "bob@example.com"}) {
		t.Errorf("recipients = %q", got)
	}
}

func TestCollectRecipients_IgnoresEmptyAddresses(t *testing.T) {
	got := collectRecipients(SendOptions{
		To:  []Address{{Address: ""}, {Address: "a@example.com"}},
		Cc:  []Address{{Address: " "}},
		Bcc: []Address{{}, {Address: "A@example.com"}, {Address: "b@example.com"}},
	})
	if !slices.Equal(got, []string{"a@example.com", "b@example.com"}) {
		t.Errorf("recipients = %q, want a and b once each", got)
	}
}

// Two ticket queues behind one mailbox are two recipients. Dropping the tag
// to spot duplicates made them one, and the second queue never saw the reply.
func TestBuildReply_AllKeepsDistinctPlusTags(t *testing.T) {
	acct := AccountConfig{Address: "me@example.com"}
	original := &Message{}
	original.From = Address{Address: "alice@example.com"}
	original.To = []Address{
		{Address: "support+billing@vendor.example"},
		{Address: "support+shipping@vendor.example"},
		{Address: "Support+Billing@vendor.example"}, // the same queue again
	}
	original.Cc = []Address{{Address: "support+returns@vendor.example"}}

	opts := BuildReply(acct, original, "Thanks.", true, false)

	wantTo := []string{"alice@example.com", "support+billing@vendor.example", "support+shipping@vendor.example"}
	if got := addressesOf(opts.To); !slices.Equal(got, wantTo) {
		t.Errorf("To = %q, want %q", got, wantTo)
	}
	if got := addressesOf(opts.Cc); !slices.Equal(got, []string{"support+returns@vendor.example"}) {
		t.Errorf("Cc = %q, want the third queue", got)
	}
}

// Mail delivered to a tagged form of one's own address is still one's own.
func TestBuildReply_AllExcludesSelfUnderAPlusTag(t *testing.T) {
	acct := AccountConfig{Address: "me@example.com"}
	original := &Message{}
	original.From = Address{Address: "alice@example.com"}
	original.To = []Address{{Address: "Me+lists@Example.com"}, {Address: "bob@example.com"}}

	opts := BuildReply(acct, original, "Thanks.", true, false)

	if got := addressesOf(opts.To); !slices.Equal(got, []string{"alice@example.com", "bob@example.com"}) {
		t.Errorf("To = %q, want alice and bob without the account itself", got)
	}
}

// Reply-all on something one sent oneself continues the conversation with the
// people it went to. It does not put the sender first among the recipients.
func TestBuildReply_AllOnOwnSentMailAddressesTheRecipients(t *testing.T) {
	acct := AccountConfig{Address: "me@example.com"}
	original := &Message{}
	original.From = Address{Address: "me@example.com"}
	original.To = []Address{{Address: "bob@example.com"}}
	original.Cc = []Address{{Address: "carol@example.com"}, {Address: "me@example.com"}}

	opts := BuildReply(acct, original, "One more thing.", true, false)

	if got := addressesOf(opts.To); !slices.Equal(got, []string{"bob@example.com"}) {
		t.Errorf("To = %q, want bob", got)
	}
	if got := addressesOf(opts.Cc); !slices.Equal(got, []string{"carol@example.com"}) {
		t.Errorf("Cc = %q, want carol", got)
	}
}

// A note to oneself has nobody else on it, and replying to it has to go
// somewhere.
func TestBuildReply_AllOnANoteToSelfStillHasARecipient(t *testing.T) {
	acct := AccountConfig{Address: "me@example.com"}
	original := &Message{}
	original.From = Address{Address: "me@example.com"}
	original.To = []Address{{Address: "me@example.com"}}

	opts := BuildReply(acct, original, "And another.", true, false)

	if got := addressesOf(opts.To); !slices.Equal(got, []string{"me@example.com"}) {
		t.Errorf("To = %q, want the account itself", got)
	}
}

// A Reply-To that lists an address twice is answered once.
func TestBuildReply_DoesNotRepeatAReplyToAddress(t *testing.T) {
	acct := AccountConfig{Address: "me@example.com"}
	original := &Message{}
	original.From = Address{Address: "alice@example.com"}
	original.ReplyTo = []Address{{Address: "list@example.org"}, {Address: "LIST@example.org"}}

	for _, all := range []bool{false, true} {
		opts := BuildReply(acct, original, "Agreed.", all, false)
		if got := addressesOf(opts.To); !slices.Equal(got, []string{"list@example.org"}) {
			t.Errorf("reply-all %v: To = %q, want the list once", all, got)
		}
	}
}

// Some servers call it "Junk Mail" and set no special-use attribute.
func TestMatchSpecialFolder_KnowsJunkMail(t *testing.T) {
	folders := []Folder{{Name: "INBOX"}, {Name: "Junk Mail"}}
	got, ok := matchSpecialFolder(folders, "\\Junk", "")
	if !ok || got != "Junk Mail" {
		t.Errorf("\\Junk resolved to %q (%v), want Junk Mail", got, ok)
	}
}
