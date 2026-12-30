package mail

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// A draft that could not be read in full is not sent. Sending it would put
// a shortened message in the recipient's inbox and then remove the only
// complete copy.
func TestSendDraft_RefusesADraftItCouldNotReadInFull(t *testing.T) {
	smtpSrv := newTestSMTPServer(t, smtpFailures{})
	client, user := newTestIMAPClient(t, AccountConfig{})
	ctx := context.Background()
	for _, name := range []string{"Drafts", "Sent"} {
		if err := user.Create(name, nil); err != nil {
			t.Fatalf("creating %s: %v", name, err)
		}
	}

	// The attachment's base64 stops in the middle of a group.
	raw := "From: " + testIMAPUser + "\r\n" +
		"To: bob@example.com\r\n" +
		"Subject: Report\r\n" +
		"MIME-Version: 1.0\r\n" +
		"Content-Type: multipart/mixed; boundary=BOUND\r\n" +
		"\r\n" +
		"--BOUND\r\n" +
		"Content-Type: text/plain\r\n" +
		"\r\n" +
		"See attached.\r\n" +
		"--BOUND\r\n" +
		"Content-Type: application/pdf\r\n" +
		"Content-Disposition: attachment; filename=\"report.pdf\"\r\n" +
		"Content-Transfer-Encoding: base64\r\n" +
		"\r\n" +
		"SGVsbG8sIHdvcmxkIQ\r\n" +
		"--BOUND--\r\n"
	uid := appendRawTestMessage(t, client, "Drafts", raw, []string{"\\Draft"})

	_, err := SendDraft(ctx, smtpAccount(smtpSrv), client, uid, discardLogger())
	if err == nil {
		t.Fatal("sent a draft whose attachment could not be read in full")
	}
	if !errors.Is(err, ErrDraftIncomplete) {
		t.Errorf("error %v should wrap ErrDraftIncomplete", err)
	}
	if !strings.Contains(err.Error(), "report.pdf") {
		t.Errorf("error %q should say what could not be read", err)
	}

	smtpSrv.mu.Lock()
	delivered := smtpSrv.data
	smtpSrv.mu.Unlock()
	if delivered != nil {
		t.Error("something was delivered")
	}
	if left := existing(t, client, "Drafts", uid); len(left) != 1 {
		t.Error("the draft is gone")
	}
	if sent, _ := client.ListEnvelopes(ctx, "Sent", 10, 0); len(sent) != 0 {
		t.Errorf("Sent holds %d messages, want none", len(sent))
	}
}

// A draft written in another mail client, with a picture in its text, goes
// out with the picture.
func TestSendDraft_KeepsAPictureInTheText(t *testing.T) {
	smtpSrv := newTestSMTPServer(t, smtpFailures{})
	client, user := newTestIMAPClient(t, AccountConfig{})
	ctx := context.Background()
	for _, name := range []string{"Drafts", "Sent"} {
		if err := user.Create(name, nil); err != nil {
			t.Fatalf("creating %s: %v", name, err)
		}
	}

	raw := "From: " + testIMAPUser + "\r\n" +
		"To: bob@example.com\r\n" +
		"Subject: With a picture\r\n" +
		"MIME-Version: 1.0\r\n" +
		"Content-Type: multipart/related; boundary=R\r\n" +
		"\r\n" +
		"--R\r\n" +
		"Content-Type: text/html; charset=utf-8\r\n" +
		"\r\n" +
		"<p>Look: <img src=\"cid:logo@example.com\"></p>\r\n" +
		"--R\r\n" +
		"Content-Type: image/png; name=\"logo.png\"\r\n" +
		"Content-ID: <logo@example.com>\r\n" +
		"Content-Transfer-Encoding: base64\r\n" +
		"\r\n" +
		"UE5HREFUQQ==\r\n" +
		"--R\r\n" +
		"Content-Type: text/calendar; method=REQUEST\r\n" +
		"\r\n" +
		"BEGIN:VCALENDAR\r\nEND:VCALENDAR\r\n" +
		"--R--\r\n"
	uid := appendRawTestMessage(t, client, "Drafts", raw, []string{"\\Draft"})

	res, err := SendDraft(ctx, smtpAccount(smtpSrv), client, uid, discardLogger())
	if err != nil {
		t.Fatalf("SendDraft: %v", err)
	}
	if len(res.Warnings) != 0 {
		t.Errorf("warnings: %v", res.Warnings)
	}

	smtpSrv.mu.Lock()
	delivered := string(smtpSrv.data)
	smtpSrv.mu.Unlock()
	if !strings.Contains(delivered, "multipart/related") {
		t.Errorf("delivered message has no multipart/related:\n%s", delivered)
	}
	msg, err := ParseMessage(strings.NewReader(delivered))
	if err != nil {
		t.Fatalf("parsing what was delivered: %v", err)
	}
	if !strings.Contains(msg.HTMLBody, "cid:logo@example.com") {
		t.Errorf("HTMLBody = %q", msg.HTMLBody)
	}
	if len(msg.Attachments) != 2 {
		t.Fatalf("delivered %d attachments, want the picture and the invitation: %+v", len(msg.Attachments), msg.Attachments)
	}
	logo := msg.Attachments[0]
	if !logo.Inline || logo.ContentID != "logo@example.com" || string(logo.Data) != "PNGDATA" {
		t.Errorf("picture arrived as %+v", logo)
	}
	if invite := msg.Attachments[1]; invite.ContentType != "text/calendar" || !strings.Contains(string(invite.Data), "VCALENDAR") {
		t.Errorf("invitation arrived as %+v", invite)
	}
}

// Forwarding carries the pictures of the original along as files, since the
// new message's text does not show them.
func TestBuildForward_CarriesInlineParts(t *testing.T) {
	original := &Message{
		Envelope: Envelope{Subject: "Look", From: Address{Address: "alice@example.com"}},
		HTMLBody: `<img src="cid:logo">`,
		Attachments: []Attachment{
			{Filename: "logo.png", ContentType: "image/png", Data: []byte("PNG"), Inline: true, ContentID: "logo"},
			{Filename: "a.pdf", ContentType: "application/pdf", Data: []byte("PDF")},
		},
	}
	opts := BuildForward(AccountConfig{Address: "me@example.com"}, original, []Address{{Address: "bob@example.com"}}, "FYI")
	if len(opts.Attachments) != 2 {
		t.Fatalf("forward carries %d attachments, want 2", len(opts.Attachments))
	}
	data, err := ComposeMessage(opts)
	if err != nil {
		t.Fatalf("ComposeMessage: %v", err)
	}
	msg, err := ParseMessage(strings.NewReader(string(data)))
	if err != nil {
		t.Fatalf("ParseMessage: %v", err)
	}
	if len(msg.Attachments) != 2 || string(msg.Attachments[0].Data) != "PNG" {
		t.Errorf("forwarded attachments = %+v", msg.Attachments)
	}
}
