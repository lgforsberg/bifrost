package mail

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func originalForReply() *Message {
	m := &Message{}
	m.From = Address{Name: "Alice", Address: "alice@example.com"}
	m.To = []Address{{Address: "me@example.com"}}
	m.Date = time.Date(2026, 6, 15, 10, 30, 0, 0, time.UTC)
	m.Subject = "Lunch?"
	m.MessageID = "orig@example.com"
	m.TextBody = "Are you free on Friday?"
	m.Attachments = []Attachment{{Filename: "menu.pdf", ContentType: "application/pdf", Data: []byte("PDF")}}
	return m
}

// composedBodies composes opts and reads both alternatives back, which is
// what a recipient's mail client would be choosing between.
func composedBodies(t *testing.T, opts SendOptions) (text, html string) {
	t.Helper()
	data, err := ComposeMessage(opts)
	if err != nil {
		t.Fatalf("ComposeMessage: %v", err)
	}
	msg, err := ParseMessage(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("ParseMessage: %v", err)
	}
	return msg.TextBody, msg.HTMLBody
}

// An answer written only as HTML still has to reach somebody reading the
// plain-text part. Without this they get the quoted original and nothing
// else: a reply with no reply in it.
func TestBuildReplyHTML_HTMLOnlyAnswerIsInBothParts(t *testing.T) {
	account := AccountConfig{Address: "me@example.com"}
	opts := BuildReplyHTML(account, originalForReply(), "", "<p>Yes, <b>Friday</b> works.</p>", false, true)

	text, html := composedBodies(t, opts)
	if !strings.Contains(text, "Yes, Friday works.") {
		t.Errorf("the plain-text part has no answer in it:\n%s", text)
	}
	if !strings.Contains(html, "<b>Friday</b>") {
		t.Errorf("the HTML part has no answer in it:\n%s", html)
	}
	for name, part := range map[string]string{"plain-text": text, "HTML": html} {
		if n := strings.Count(part, "Are you free on Friday?"); n != 1 {
			t.Errorf("the %s part quotes the original %d times, want once:\n%s", name, n, part)
		}
	}
	if strings.Index(text, "Yes, Friday works.") > strings.Index(text, "Are you free") {
		t.Errorf("the answer comes after the quote:\n%s", text)
	}
	if opts.InReplyTo != "orig@example.com" || opts.Subject != "Re: Lunch?" {
		t.Errorf("reply headers: In-Reply-To %q, Subject %q", opts.InReplyTo, opts.Subject)
	}
}

func TestBuildReplyHTML_BothGivenAreBothKept(t *testing.T) {
	account := AccountConfig{Address: "me@example.com"}
	opts := BuildReplyHTML(account, originalForReply(), "Plain yes.", "<p>Rich yes.</p>", false, true)

	text, html := composedBodies(t, opts)
	if !strings.Contains(text, "Plain yes.") || strings.Contains(text, "Rich yes.") {
		t.Errorf("plain-text part:\n%s", text)
	}
	if !strings.Contains(html, "Rich yes.") || !strings.Contains(html, "Are you free on Friday?") {
		t.Errorf("HTML part:\n%s", html)
	}
}

func TestBuildReplyHTML_WithoutAQuote(t *testing.T) {
	account := AccountConfig{Address: "me@example.com"}
	opts := BuildReplyHTML(account, originalForReply(), "", "<p>Yes.</p>", false, false)

	text, html := composedBodies(t, opts)
	if strings.TrimSpace(text) != "Yes." {
		t.Errorf("plain-text part = %q", text)
	}
	if strings.Contains(html, "Are you free") {
		t.Errorf("HTML part quotes the original:\n%s", html)
	}
}

// With no HTML there is nothing to add: it is BuildReply.
func TestBuildReplyHTML_TextOnlyIsBuildReply(t *testing.T) {
	account := AccountConfig{Address: "me@example.com"}
	got := BuildReplyHTML(account, originalForReply(), "Yes.", "", true, true)
	want := BuildReply(account, originalForReply(), "Yes.", true, true)
	if got.TextBody != want.TextBody || got.HTMLBody != "" {
		t.Errorf("TextBody = %q, HTMLBody = %q; want %q and none", got.TextBody, got.HTMLBody, want.TextBody)
	}
}

func TestBuildForwardHTML_HTMLOnlyNoteIsInBothParts(t *testing.T) {
	account := AccountConfig{Address: "me@example.com"}
	to := []Address{{Address: "bob@example.com"}}
	opts := BuildForwardHTML(account, originalForReply(), to, "", "<p>See <i>below</i>.</p>")

	text, html := composedBodies(t, opts)
	if !strings.Contains(text, "See below.") {
		t.Errorf("the plain-text part has no note in it:\n%s", text)
	}
	if !strings.Contains(html, "<i>below</i>") {
		t.Errorf("the HTML part has no note in it:\n%s", html)
	}
	for name, part := range map[string]string{"plain-text": text, "HTML": html} {
		if n := strings.Count(part, "Are you free on Friday?"); n != 1 {
			t.Errorf("the %s part carries the original %d times, want once:\n%s", name, n, part)
		}
	}
	if len(opts.Attachments) != 1 || opts.Subject != "Fwd: Lunch?" {
		t.Errorf("forward carries %d attachments under %q", len(opts.Attachments), opts.Subject)
	}
}

func TestBuildForwardHTML_TextOnlyIsBuildForward(t *testing.T) {
	account := AccountConfig{Address: "me@example.com"}
	to := []Address{{Address: "bob@example.com"}}
	got := BuildForwardHTML(account, originalForReply(), to, "FYI", "")
	want := BuildForward(account, originalForReply(), to, "FYI")
	if got.TextBody != want.TextBody || got.HTMLBody != "" {
		t.Errorf("TextBody = %q, HTMLBody = %q; want %q and none", got.TextBody, got.HTMLBody, want.TextBody)
	}
}
