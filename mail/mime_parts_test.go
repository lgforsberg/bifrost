package mail

import (
	"strings"
	"testing"
)

// A message is more than its first text part. Everything else in it used to
// fall out of the parser without a word: pictures shown inline, text after
// an attachment, invitations.
func TestParseMessage_KeepsEveryPart(t *testing.T) {
	raw := "From: alice@example.com\r\n" +
		"Subject: Everything\r\n" +
		"MIME-Version: 1.0\r\n" +
		"Content-Type: multipart/mixed; boundary=B\r\n" +
		"\r\n" +
		"--B\r\n" +
		"Content-Type: text/plain; charset=utf-8\r\n" +
		"\r\n" +
		"first text\r\n" +
		"--B\r\n" +
		"Content-Type: image/png\r\n" +
		"Content-Disposition: inline; filename=\"photo.png\"\r\n" +
		"Content-ID: <photo@example.com>\r\n" +
		"\r\n" +
		"PNGDATA\r\n" +
		"--B\r\n" +
		"Content-Type: text/plain; charset=utf-8\r\n" +
		"\r\n" +
		"second text\r\n" +
		"--B\r\n" +
		"Content-Type: text/calendar; method=REQUEST; charset=utf-8\r\n" +
		"\r\n" +
		"BEGIN:VCALENDAR\r\nEND:VCALENDAR\r\n" +
		"--B\r\n" +
		"Content-Type: text/csv; name=\"numbers.csv\"\r\n" +
		"\r\n" +
		"a,b\r\n1,2\r\n" +
		"--B\r\n" +
		"Content-Type: image/gif\r\n" +
		"Content-Disposition: inline\r\n" +
		"\r\n" +
		"GIFDATA\r\n" +
		"--B--\r\n"

	msg, err := ParseMessage(strings.NewReader(raw))
	if err != nil {
		t.Fatalf("ParseMessage: %v", err)
	}
	if len(msg.Warnings) != 0 {
		t.Errorf("warnings on a well-formed message: %v", msg.Warnings)
	}

	if !strings.Contains(msg.TextBody, "first text") || !strings.Contains(msg.TextBody, "second text") {
		t.Errorf("TextBody = %q, want both text parts", msg.TextBody)
	}
	if strings.Index(msg.TextBody, "first text") > strings.Index(msg.TextBody, "second text") {
		t.Errorf("TextBody = %q, want the parts in their order", msg.TextBody)
	}

	if len(msg.Attachments) != 4 {
		t.Fatalf("got %d attachments, want the picture, the invitation, the table and the second picture: %+v",
			len(msg.Attachments), msg.Attachments)
	}

	photo := msg.Attachments[0]
	if photo.Filename != "photo.png" || photo.ContentType != "image/png" || !photo.Inline ||
		photo.ContentID != "photo@example.com" || string(photo.Data) != "PNGDATA" {
		t.Errorf("inline picture = %+v", photo)
	}

	invite := msg.Attachments[1]
	if invite.ContentType != "text/calendar" || invite.Inline || !strings.Contains(string(invite.Data), "VCALENDAR") {
		t.Errorf("invitation = %+v", invite)
	}
	if !strings.HasSuffix(invite.Filename, ".ics") {
		t.Errorf("invitation is named %q, want a name it can be saved under", invite.Filename)
	}

	table := msg.Attachments[2]
	if table.Filename != "numbers.csv" || table.ContentType != "text/csv" {
		t.Errorf("table = %+v", table)
	}

	second := msg.Attachments[3]
	if second.ContentType != "image/gif" || !second.Inline || !strings.HasSuffix(second.Filename, ".gif") {
		t.Errorf("second picture = %+v", second)
	}
	if second.Filename == invite.Filename {
		t.Errorf("two unnamed parts share the name %q", second.Filename)
	}
}

// The usual shape of an HTML message with pictures in it: the picture has a
// Content-ID and no disposition at all.
func TestParseMessage_RelatedPictureIsInline(t *testing.T) {
	raw := "From: alice@example.com\r\n" +
		"Subject: Related\r\n" +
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
		"\r\n" +
		"PNGDATA\r\n" +
		"--R--\r\n"

	msg, err := ParseMessage(strings.NewReader(raw))
	if err != nil {
		t.Fatalf("ParseMessage: %v", err)
	}
	if len(msg.Attachments) != 1 {
		t.Fatalf("got %d attachments, want the picture", len(msg.Attachments))
	}
	logo := msg.Attachments[0]
	if !logo.Inline || logo.ContentID != "logo@example.com" || logo.Filename != "logo.png" {
		t.Errorf("picture = %+v, want it inline under its Content-ID", logo)
	}
}

// A file attached the ordinary way is not inline, Content-ID or not.
func TestParseMessage_AttachmentIsNotInline(t *testing.T) {
	raw := "From: alice@example.com\r\n" +
		"MIME-Version: 1.0\r\n" +
		"Content-Type: multipart/mixed; boundary=B\r\n" +
		"\r\n" +
		"--B\r\n" +
		"Content-Type: text/plain\r\n" +
		"\r\n" +
		"See attached.\r\n" +
		"--B\r\n" +
		"Content-Type: application/pdf\r\n" +
		"Content-Disposition: attachment; filename=\"a.pdf\"\r\n" +
		"Content-ID: <a@example.com>\r\n" +
		"\r\n" +
		"PDFDATA\r\n" +
		"--B--\r\n"

	msg, err := ParseMessage(strings.NewReader(raw))
	if err != nil {
		t.Fatalf("ParseMessage: %v", err)
	}
	if len(msg.Attachments) != 1 || msg.Attachments[0].Inline {
		t.Errorf("attachments = %+v, want one that is not inline", msg.Attachments)
	}
	if msg.Attachments[0].ContentID != "a@example.com" {
		t.Errorf("ContentID = %q", msg.Attachments[0].ContentID)
	}
}

// Apple Mail writes the HTML rendition as several parts with the pictures
// between them. The text rendition is one part and must not be repeated.
func TestParseMessage_HTMLInSeveralParts(t *testing.T) {
	raw := "From: alice@example.com\r\n" +
		"MIME-Version: 1.0\r\n" +
		"Content-Type: multipart/alternative; boundary=A\r\n" +
		"\r\n" +
		"--A\r\n" +
		"Content-Type: text/plain; charset=utf-8\r\n" +
		"\r\n" +
		"Before and after the picture.\r\n" +
		"--A\r\n" +
		"Content-Type: multipart/mixed; boundary=M\r\n" +
		"\r\n" +
		"--M\r\n" +
		"Content-Type: text/html; charset=utf-8\r\n" +
		"\r\n" +
		"<p>Before</p>\r\n" +
		"--M\r\n" +
		"Content-Type: image/jpeg; name=\"p.jpg\"\r\n" +
		"Content-Disposition: inline; filename=\"p.jpg\"\r\n" +
		"\r\n" +
		"JPEGDATA\r\n" +
		"--M\r\n" +
		"Content-Type: text/html; charset=utf-8\r\n" +
		"\r\n" +
		"<p>After</p>\r\n" +
		"--M--\r\n" +
		"--A--\r\n"

	msg, err := ParseMessage(strings.NewReader(raw))
	if err != nil {
		t.Fatalf("ParseMessage: %v", err)
	}
	if !strings.Contains(msg.HTMLBody, "<p>Before</p>") || !strings.Contains(msg.HTMLBody, "<p>After</p>") {
		t.Errorf("HTMLBody = %q, want both parts", msg.HTMLBody)
	}
	if strings.TrimSpace(msg.TextBody) != "Before and after the picture." {
		t.Errorf("TextBody = %q, want the text rendition and nothing added to it", msg.TextBody)
	}
	if len(msg.Attachments) != 1 || !msg.Attachments[0].Inline {
		t.Errorf("attachments = %+v, want the inline picture", msg.Attachments)
	}
}

// A mailing list adds its footer as a text part after the message proper. It
// belongs to the message whichever rendition is read.
func TestParseMessage_TextAfterTheAlternativesReachesBothBodies(t *testing.T) {
	raw := "From: alice@example.com\r\n" +
		"MIME-Version: 1.0\r\n" +
		"Content-Type: multipart/mixed; boundary=M\r\n" +
		"\r\n" +
		"--M\r\n" +
		"Content-Type: multipart/alternative; boundary=A\r\n" +
		"\r\n" +
		"--A\r\n" +
		"Content-Type: text/plain; charset=utf-8\r\n" +
		"\r\n" +
		"The message.\r\n" +
		"--A\r\n" +
		"Content-Type: text/html; charset=utf-8\r\n" +
		"\r\n" +
		"<p>The <b>message</b>.</p>\r\n" +
		"--A--\r\n" +
		"--M\r\n" +
		"Content-Type: text/plain; charset=utf-8\r\n" +
		"\r\n" +
		"Unsubscribe: <list@example.com>\r\n" +
		"--M--\r\n"

	msg, err := ParseMessage(strings.NewReader(raw))
	if err != nil {
		t.Fatalf("ParseMessage: %v", err)
	}
	if !strings.Contains(msg.TextBody, "The message.") || !strings.Contains(msg.TextBody, "Unsubscribe: <list@example.com>") {
		t.Errorf("TextBody = %q", msg.TextBody)
	}
	if strings.Count(msg.TextBody, "The message.") != 1 {
		t.Errorf("TextBody = %q, the message is in it twice", msg.TextBody)
	}
	if !strings.Contains(msg.HTMLBody, "<b>message</b>") {
		t.Errorf("HTMLBody = %q", msg.HTMLBody)
	}
	// As text, so the angle brackets of the footer are not markup.
	if !strings.Contains(msg.HTMLBody, "Unsubscribe: &lt;list@example.com&gt;") {
		t.Errorf("HTMLBody = %q, want the footer in it, escaped", msg.HTMLBody)
	}
	if len(msg.Attachments) != 0 {
		t.Errorf("attachments = %+v, want none", msg.Attachments)
	}
}

// One body in one part comes through exactly as written.
func TestParseMessage_SingleBodiesAreUntouched(t *testing.T) {
	html := "From: a@example.com\r\nContent-Type: text/html; charset=utf-8\r\n\r\n<p>Only HTML</p>\r\n"
	msg, err := ParseMessage(strings.NewReader(html))
	if err != nil {
		t.Fatalf("ParseMessage: %v", err)
	}
	if msg.TextBody != "" || msg.HTMLBody != "<p>Only HTML</p>\r\n" {
		t.Errorf("TextBody %q, HTMLBody %q", msg.TextBody, msg.HTMLBody)
	}

	text := "From: a@example.com\r\nContent-Type: text/plain; charset=utf-8\r\n\r\nOnly text\r\n"
	msg, err = ParseMessage(strings.NewReader(text))
	if err != nil {
		t.Fatalf("ParseMessage: %v", err)
	}
	if msg.TextBody != "Only text\r\n" || msg.HTMLBody != "" {
		t.Errorf("TextBody %q, HTMLBody %q", msg.TextBody, msg.HTMLBody)
	}
}

// A picture the HTML refers to travels with it, in the structure mail
// clients expect, and comes back out the way it went in.
func TestComposeMessage_EmbedsAPictureTheHTMLRefersTo(t *testing.T) {
	opts := SendOptions{
		From:     Address{Address: "alice@example.com"},
		To:       []Address{{Address: "bob@example.com"}},
		Subject:  "With a picture",
		HTMLBody: `<p>Look: <img src="cid:logo@example.com"></p>`,
		Attachments: []Attachment{
			{Filename: "logo.png", ContentType: "image/png", Data: []byte("PNGDATA"), Inline: true, ContentID: "logo@example.com"},
			{Filename: "report.pdf", ContentType: "application/pdf", Data: []byte("PDFDATA")},
			{Filename: "loose.gif", ContentType: "image/gif", Data: []byte("GIFDATA"), Inline: true, ContentID: "unused@example.com"},
		},
	}

	data, err := ComposeMessage(opts)
	if err != nil {
		t.Fatalf("ComposeMessage: %v", err)
	}
	raw := string(data)
	for _, want := range []string{"multipart/mixed", "multipart/related", "multipart/alternative", "Content-Id: <logo@example.com>"} {
		if !strings.Contains(raw, want) {
			t.Errorf("composed message lacks %q:\n%s", want, raw)
		}
	}
	if related, pdf := strings.Index(raw, "multipart/related"), strings.Index(raw, "report.pdf"); related > pdf {
		t.Error("the body should come before the attachments")
	}

	msg, err := ParseMessage(strings.NewReader(raw))
	if err != nil {
		t.Fatalf("ParseMessage: %v", err)
	}
	if len(msg.Warnings) != 0 {
		t.Errorf("warnings: %v", msg.Warnings)
	}
	if !strings.Contains(msg.HTMLBody, "cid:logo@example.com") {
		t.Errorf("HTMLBody = %q", msg.HTMLBody)
	}
	if len(msg.Attachments) != 3 {
		t.Fatalf("got %d attachments back, want 3: %+v", len(msg.Attachments), msg.Attachments)
	}
	byName := map[string]Attachment{}
	for _, a := range msg.Attachments {
		byName[a.Filename] = a
	}
	if a := byName["logo.png"]; !a.Inline || a.ContentID != "logo@example.com" || string(a.Data) != "PNGDATA" {
		t.Errorf("logo came back as %+v", a)
	}
	if a := byName["report.pdf"]; a.Inline || string(a.Data) != "PDFDATA" {
		t.Errorf("report came back as %+v", a)
	}
	// Nothing refers to it, so it is not tucked into the related part where
	// some clients would hide it.
	if a := byName["loose.gif"]; !a.Inline || a.ContentID != "unused@example.com" || string(a.Data) != "GIFDATA" {
		t.Errorf("unreferenced picture came back as %+v", a)
	}
}

// Without attachments of the ordinary kind there is no need for the outer
// wrapper.
func TestComposeMessage_EmbeddedPictureAlone(t *testing.T) {
	data, err := ComposeMessage(SendOptions{
		From:     Address{Address: "alice@example.com"},
		To:       []Address{{Address: "bob@example.com"}},
		HTMLBody: `<img src="cid:one">`,
		Attachments: []Attachment{
			{Filename: "one.png", ContentType: "image/png", Data: []byte("PNGDATA"), Inline: true, ContentID: "one"},
		},
	})
	if err != nil {
		t.Fatalf("ComposeMessage: %v", err)
	}
	raw := string(data)
	if !strings.Contains(raw, "multipart/related") || strings.Contains(raw, "multipart/mixed") {
		t.Errorf("want related at the top and no mixed wrapper:\n%s", raw)
	}
	msg, err := ParseMessage(strings.NewReader(raw))
	if err != nil {
		t.Fatalf("ParseMessage: %v", err)
	}
	if len(msg.Attachments) != 1 || !msg.Attachments[0].Inline || msg.Attachments[0].ContentID != "one" {
		t.Errorf("attachments = %+v", msg.Attachments)
	}
}
