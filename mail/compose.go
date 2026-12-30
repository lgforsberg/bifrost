package mail

import (
	"bytes"
	"mime"
	"net/netip"
	"strings"
	"time"

	message "github.com/emersion/go-message"
	"github.com/emersion/go-message/mail"
	"github.com/google/uuid"
)

// ComposeMessage builds an RFC 822 message from SendOptions and returns
// the raw bytes. Pure composition — no I/O, no context needed.
//
// The Bcc header is never written. Blind-copied recipients belong in the SMTP
// envelope; emitting the header would disclose them to every other recipient.
func ComposeMessage(opts SendOptions) ([]byte, error) {
	return composeMessage(opts, false)
}

// composeMessage optionally retains the Bcc header. Only copies that stay on
// the server (Sent, Drafts) may keep it; never hand such bytes to SMTP.
func composeMessage(opts SendOptions, includeBcc bool) ([]byte, error) {
	var buf bytes.Buffer

	var h mail.Header
	h.SetDate(time.Now().UTC())
	msgID := opts.MessageID
	if msgID == "" {
		msgID = messageIDFor(opts.From.Address)
	}
	h.SetMessageID(msgID)
	h.SetSubject(opts.Subject)

	h.SetAddressList("From", []*mail.Address{
		{Name: opts.From.Name, Address: opts.From.Address},
	})

	toAddrs := make([]*mail.Address, len(opts.To))
	for i, a := range opts.To {
		toAddrs[i] = &mail.Address{Name: a.Name, Address: a.Address}
	}
	h.SetAddressList("To", toAddrs)

	if len(opts.Cc) > 0 {
		ccAddrs := make([]*mail.Address, len(opts.Cc))
		for i, a := range opts.Cc {
			ccAddrs[i] = &mail.Address{Name: a.Name, Address: a.Address}
		}
		h.SetAddressList("Cc", ccAddrs)
	}

	if includeBcc && len(opts.Bcc) > 0 {
		bccAddrs := make([]*mail.Address, len(opts.Bcc))
		for i, a := range opts.Bcc {
			bccAddrs[i] = &mail.Address{Name: a.Name, Address: a.Address}
		}
		h.SetAddressList("Bcc", bccAddrs)
	}

	if opts.InReplyTo != "" {
		h.SetMsgIDList("In-Reply-To", []string{opts.InReplyTo})
	}
	if len(opts.References) > 0 {
		h.SetMsgIDList("References", opts.References)
	}

	// An HTML message still gets a text/plain alternative, so it reads as
	// something in a client that will not render HTML and does not look like
	// an empty message to a spam filter. Derived only when the caller left it
	// empty; a text body that was supplied is always preferred.
	if opts.HTMLBody != "" && opts.TextBody == "" {
		opts.TextBody = htmlToText(opts.HTMLBody)
	}

	if err := messageTree(opts).write(func(part message.Header) (*message.Writer, error) {
		// The root carries the message's own header fields beside those
		// that describe its content.
		root := h.Header.Copy()
		fields := part.Fields()
		for fields.Next() {
			root.Set(fields.Key(), fields.Value())
		}
		return message.CreateWriter(&buf, root)
	}); err != nil {
		return nil, err
	}

	return buf.Bytes(), nil
}

// mimePart is one node of the message being written: a leaf with a body, or
// a multipart with children.
type mimePart struct {
	header   message.Header
	body     []byte
	children []*mimePart
}

// write emits the part through create, which opens it either as the message
// itself or as a child of the multipart around it.
func (p *mimePart) write(create func(message.Header) (*message.Writer, error)) error {
	w, err := create(p.header)
	if err != nil {
		return err
	}
	if len(p.children) == 0 {
		if _, err := w.Write(p.body); err != nil {
			return err
		}
		return w.Close()
	}
	for _, child := range p.children {
		if err := child.write(w.CreatePart); err != nil {
			return err
		}
	}
	return w.Close()
}

// messageTree lays a message out the way mail clients expect to find it:
//
//	multipart/mixed                 only with attachments
//	  multipart/related             only with pictures the HTML refers to
//	    multipart/alternative       only with an HTML body
//	      text/plain
//	      text/html
//	    the pictures
//	  the attachments
//
// A level that has nothing to hold is left out, down to a bare text/plain
// message.
func messageTree(opts SendOptions) *mimePart {
	var embedded, attached []Attachment
	for _, att := range opts.Attachments {
		if isEmbedded(att, opts.HTMLBody) {
			embedded = append(embedded, att)
		} else {
			attached = append(attached, att)
		}
	}
	nested := len(embedded) > 0 || len(attached) > 0

	var root *mimePart
	if opts.HTMLBody != "" {
		root = multipart("alternative",
			textPart("text/plain", opts.TextBody, true),
			textPart("text/html", opts.HTMLBody, true))
	} else {
		root = textPart("text/plain", opts.TextBody, nested)
	}

	if len(embedded) > 0 {
		root = multipart("related", root)
		for _, att := range embedded {
			root.children = append(root.children, filePart(att))
		}
	}
	if len(attached) > 0 {
		root = multipart("mixed", root)
		for _, att := range attached {
			root.children = append(root.children, filePart(att))
		}
	}
	return root
}

// isEmbedded reports whether an attachment belongs inside the HTML body's
// multipart/related: it is inline and the HTML refers to it. An inline part
// nothing refers to goes beside the body instead, where every client lists
// it; tucked into the related part, some would show it nowhere.
func isEmbedded(att Attachment, htmlBody string) bool {
	return att.Inline && att.ContentID != "" && strings.Contains(htmlBody, "cid:"+att.ContentID)
}

func multipart(subtype string, children ...*mimePart) *mimePart {
	p := &mimePart{children: children}
	p.header.Set("Content-Type", "multipart/"+subtype)
	return p
}

// textPart is a body part. Inside a multipart it says it is inline, which
// keeps a reader from offering the text of the message as a file.
func textPart(contentType, body string, nested bool) *mimePart {
	p := &mimePart{body: []byte(body)}
	p.header.SetContentType(contentType, map[string]string{"charset": "utf-8"})
	p.header.Set("Content-Transfer-Encoding", "quoted-printable")
	if nested {
		p.header.Set("Content-Disposition", "inline")
	}
	return p
}

// filePart is an attachment, or an inline part such as a picture. The
// Content-ID is written whenever there is one, since it is what HTML uses to
// refer to the part.
func filePart(att Attachment) *mimePart {
	p := &mimePart{body: att.Data}

	ct := att.ContentType
	if ct == "" {
		ct = contentTypeFromFilename(att.Filename)
	}
	if mediaType, params, err := mime.ParseMediaType(ct); err == nil {
		p.header.SetContentType(mediaType, params)
	} else {
		p.header.SetContentType(ct, nil)
	}

	disposition := "attachment"
	if att.Inline {
		disposition = "inline"
	}
	var params map[string]string
	if att.Filename != "" {
		params = map[string]string{"filename": att.Filename}
	}
	p.header.SetContentDisposition(disposition, params)
	p.header.Set("Content-Transfer-Encoding", "base64")
	if att.ContentID != "" {
		p.header.Set("Content-Id", "<"+att.ContentID+">")
	}
	return p
}

// fallbackMessageIDDomain is used when the sender's address yields nothing
// usable. It is deliberately not the machine's name.
const fallbackMessageIDDomain = "bifrost.local"

// messageIDFor builds a Message-ID for mail sent from address.
//
// The right hand side is the sender's own domain, which is what RFC 5322 asks
// for: a domain the sender is entitled to speak for. It used to be the
// machine's hostname, which put the name of a laptop or an internal server
// into a header that every recipient keeps forever, and told them nothing
// they could use.
func messageIDFor(address string) string {
	_, _, domain := ParsePlusAddress(address)
	domain = strings.Trim(strings.TrimSpace(domain), "[]")

	// An address literal is a legal domain but a poor identifier: it is not
	// stable, not the sender's to claim, and filters treat it with suspicion.
	if domain == "" || isIPAddr(domain) || strings.ContainsAny(domain, " <>@\"") {
		domain = fallbackMessageIDDomain
	}
	return uuid.New().String() + "@" + domain
}

func isIPAddr(s string) bool {
	_, err := netip.ParseAddr(s)
	return err == nil
}
