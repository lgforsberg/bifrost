package mail

import (
	"bytes"
	"errors"
	"fmt"
	"html"
	"io"
	"mime"
	"path/filepath"
	"strings"
	"time"

	message "github.com/emersion/go-message"

	// Registers decoders for non-UTF-8 charsets. Without it go-message handles
	// only utf-8 and us-ascii, and iso-8859-x or windows-125x mail fails to parse.
	_ "github.com/emersion/go-message/charset"
	"github.com/emersion/go-message/mail"
)

// maxConsecutiveBadParts bounds how many failing parts in a row the walk will
// skip. A truncated or malformed body makes NextPart report the same failure
// on every call without advancing, so an unbounded skip would never terminate.
const maxConsecutiveBadParts = 10

// ParseMessage reads an RFC 2822 message from r and extracts headers,
// text/html bodies, and attachments. Pure parsing — no I/O beyond the reader.
//
// Parsing is best-effort. A message whose MIME structure breaks part way
// through yields the headers and whatever was read before it broke, and one
// labelled with a charset or transfer encoding we cannot decode is read as
// raw bytes rather than refused. Anything lost or left undecoded is recorded
// in Message.Warnings, so best-effort never means silent.
func ParseMessage(r io.Reader) (*Message, error) {
	// message.Read rather than mail.CreateReader: both return a usable entity
	// when the charset or the transfer encoding is one they cannot decode, but
	// CreateReader throws that entity away for an unknown encoding and reports
	// only the error. Taking the error at face value there loses the whole
	// message, headers included, over one bad label.
	e, err := message.Read(r)
	if e == nil {
		return nil, err
	}

	msg := &Message{}
	if err != nil {
		msg.Warnings = append(msg.Warnings, fmt.Sprintf("message read without decoding: %v", err))
	}

	mr := mail.NewReader(e)
	h := mr.Header
	if date, err := h.Date(); err == nil {
		msg.Date = date
	}
	if subject, err := h.Subject(); err == nil {
		msg.Subject = subject
	}
	if from, err := h.AddressList("From"); err == nil && len(from) > 0 {
		msg.From = Address{Name: from[0].Name, Address: from[0].Address}
	}
	if to, err := h.AddressList("To"); err == nil {
		for _, a := range to {
			msg.To = append(msg.To, Address{Name: a.Name, Address: a.Address})
		}
	}
	// Only present on drafts and Sent copies, which are composed with it so the
	// blind recipients survive a save-and-send round trip.
	if bcc, err := h.AddressList("Bcc"); err == nil {
		for _, a := range bcc {
			msg.Bcc = append(msg.Bcc, Address{Name: a.Name, Address: a.Address})
		}
	}
	if cc, err := h.AddressList("Cc"); err == nil {
		for _, a := range cc {
			msg.Cc = append(msg.Cc, Address{Name: a.Name, Address: a.Address})
		}
	}
	// Where the sender wants answers, which is not always where the message
	// came from: mailing lists and send-as setups both rely on this.
	if replyTo, err := h.AddressList("Reply-To"); err == nil {
		for _, a := range replyTo {
			msg.ReplyTo = append(msg.ReplyTo, Address{Name: a.Name, Address: a.Address})
		}
	}
	if mid, err := h.MessageID(); err == nil {
		msg.MessageID = mid
	}
	if irts, err := h.MsgIDList("In-Reply-To"); err == nil && len(irts) > 0 {
		msg.InReplyTo = irts[0]
	}
	if refs, err := h.MsgIDList("References"); err == nil {
		msg.References = refs
	}

	parts := newPartReader(e)
	var body bodyBuilder
	badParts := 0
	leaf := 0
	for {
		p, err := parts.next()
		if errors.Is(err, io.EOF) {
			break
		}
		if p == nil {
			// Nothing to salvage. Skip it, but stop once the failures stop
			// being occasional: a broken body repeats one error indefinitely
			// without ever advancing.
			badParts++
			msg.Warnings = append(msg.Warnings, fmt.Sprintf("skipped an unreadable part: %v", err))
			if badParts >= maxConsecutiveBadParts {
				msg.Warnings = append(msg.Warnings,
					fmt.Sprintf("stopped reading after %d unreadable parts in a row", badParts))
				break
			}
			continue
		}
		badParts = 0
		leaf++
		if p.err != nil {
			// A part that could not be decoded but was handed over regardless.
			// The bytes are undecoded rather than absent, so they are worth
			// keeping; the warning is what says they may not read as text.
			msg.Warnings = append(msg.Warnings, fmt.Sprintf("part read without decoding: %v", p.err))
		}

		contentType, _, _ := p.header.ContentType()
		data, readErr := io.ReadAll(p.body)
		filename := attachmentFilename(p.header)

		if kind := bodyKind(p.header, contentType); kind != notBody && (filename == "" || !body.has(kind)) {
			if readErr != nil {
				// io.ReadAll returns what it managed to read alongside the
				// error. Keeping that prefix is the whole difference between
				// a truncated message and an apparently empty one.
				msg.Warnings = append(msg.Warnings, fmt.Sprintf(
					"%s part truncated after %d bytes: %v", contentType, len(data), readErr))
			}
			body.add(kind, p.alternative, string(data))
			continue
		}

		// Everything that is not the text of the message is kept as an
		// attachment, whatever it is and however it was labelled: a file, a
		// picture shown in the text, an invitation. A part that is dropped
		// here is a part nobody downstream can know was ever there.
		if filename == "" {
			filename = fmt.Sprintf("part-%d%s", leaf, extensionFor(contentType))
		}
		if readErr != nil {
			// Surfaced rather than withheld. A partial file is sometimes
			// still usable, and one that disappears tells the reader nothing
			// at all; the warning is what says not to trust it.
			msg.Warnings = append(msg.Warnings, fmt.Sprintf(
				"attachment %q truncated after %d bytes: %v", filename, len(data), readErr))
		}
		contentID := contentIDOf(p.header)
		msg.Attachments = append(msg.Attachments, Attachment{
			Filename:    filename,
			ContentType: contentType,
			Size:        int64(len(data)),
			Data:        data,
			ContentID:   contentID,
			Inline:      isShownInline(p, contentID),
		})
	}
	msg.TextBody, msg.HTMLBody = body.bodies()

	return msg, nil
}

// The two renditions a message's text comes in.
const (
	notBody = iota
	plainBody
	htmlBody
)

// bodyKind says whether a part is text of the message, and in which
// rendition. It is the rule go-message's mail reader uses, narrowed to the
// two types that are prose: a part marked as an attachment never is, and
// other text types (a calendar, a table, a contact card) are files.
func bodyKind(h message.Header, contentType string) int {
	if !isInlinePart(h) {
		return notBody
	}
	switch {
	case strings.HasPrefix(contentType, "text/plain"):
		return plainBody
	case strings.HasPrefix(contentType, "text/html"):
		return htmlBody
	}
	return notBody
}

// bodyBuilder assembles a message's text from its parts, in order.
//
// The text of a message is often spread over several parts: Apple Mail puts
// a picture between two of them, and a mailing list adds its footer as one
// more at the end. Parts inside one multipart/alternative are two renditions
// of the same thing and form one section, with a plain and an HTML side. A
// part outside any alternative is a section of its own and has one side
// only.
type bodyBuilder struct {
	sections []bodySection
}

type bodySection struct {
	alternative int // which multipart/alternative it is, 0 for none
	plain, html string
}

func (b *bodyBuilder) has(kind int) bool {
	for _, s := range b.sections {
		if (kind == plainBody && s.plain != "") || (kind == htmlBody && s.html != "") {
			return true
		}
	}
	return false
}

func (b *bodyBuilder) add(kind, alternative int, text string) {
	var sec *bodySection
	if alternative != 0 {
		for i := range b.sections {
			if b.sections[i].alternative == alternative {
				sec = &b.sections[i]
				break
			}
		}
	}
	if sec == nil {
		b.sections = append(b.sections, bodySection{alternative: alternative})
		sec = &b.sections[len(b.sections)-1]
	}
	if kind == plainBody {
		sec.plain = joinBody(sec.plain, text)
	} else {
		sec.html = joinBody(sec.html, text)
	}
}

// bodies returns the two renditions. A rendition exists if any section has
// it; a message that is all plain text has no HTML body, and the other way
// round. Where one exists, a section that lacks that side is filled in from
// its other side, so that the footer after an HTML message, or the HTML
// disclaimer after a plain one, is there whichever rendition is read.
func (b *bodyBuilder) bodies() (plain, htmlText string) {
	anyPlain, anyHTML := b.has(plainBody), b.has(htmlBody)
	for _, s := range b.sections {
		if anyPlain {
			side := s.plain
			if side == "" && s.html != "" {
				side = htmlToText(s.html)
			}
			plain = joinBody(plain, side)
		}
		if anyHTML {
			side := s.html
			if side == "" && s.plain != "" {
				side = "<pre>" + html.EscapeString(s.plain) + "</pre>"
			}
			htmlText = joinBody(htmlText, side)
		}
	}
	return plain, htmlText
}

// joinBody puts one piece of text after another, on a line of its own. A
// single piece is returned exactly as it was written.
func joinBody(sofar, next string) string {
	switch {
	case next == "":
		return sofar
	case sofar == "":
		return next
	case strings.HasSuffix(sofar, "\n"):
		return sofar + next
	}
	return sofar + "\n" + next
}

// contentIDOf returns a part's Content-ID without its angle brackets, the
// form a cid: address uses.
func contentIDOf(h message.Header) string {
	id := strings.TrimSpace(h.Get("Content-Id"))
	return strings.TrimSuffix(strings.TrimPrefix(id, "<"), ">")
}

// isShownInline reports whether a part that is not body text is meant to be
// shown as part of the message. Saying so in the disposition is one way.
// The other is the usual shape of an HTML message with pictures: a
// multipart/related whose pictures carry a Content-ID and no disposition.
func isShownInline(p *messagePart, contentID string) bool {
	disposition, _, _ := p.header.ContentDisposition()
	switch disposition {
	case "inline":
		return true
	case "attachment":
		return false
	}
	return p.related && contentID != ""
}

// extensionFor gives a part that came without a name an extension to be
// saved under. The table is short and fixed on purpose: the system's own
// tables differ from one machine to the next, and a name should not.
func extensionFor(contentType string) string {
	switch contentType {
	case "image/png":
		return ".png"
	case "image/jpeg", "image/jpg":
		return ".jpg"
	case "image/gif":
		return ".gif"
	case "image/webp":
		return ".webp"
	case "image/svg+xml":
		return ".svg"
	case "application/pdf":
		return ".pdf"
	case "text/calendar":
		return ".ics"
	case "text/csv":
		return ".csv"
	case "text/vcard", "text/x-vcard", "text/directory":
		return ".vcf"
	case "text/plain":
		return ".txt"
	case "text/html":
		return ".html"
	case "message/rfc822":
		return ".eml"
	case "application/zip":
		return ".zip"
	case "application/json":
		return ".json"
	}
	if strings.HasPrefix(contentType, "text/") {
		return ".txt"
	}
	return ".bin"
}

// messagePart is one leaf of a message: its header, its body, and whatever
// went wrong producing it. A non-nil err means the body is readable but was
// not decoded, which is worth keeping and worth saying.
type messagePart struct {
	header message.Header
	body   io.Reader
	err    error

	// alternative identifies the outermost multipart/alternative the part
	// sits in, 0 for none. Parts that share one are renditions of the same
	// text.
	alternative int
	// related says the part sits in a multipart/related, where a part with
	// a Content-ID is there to be shown in the text.
	related bool
}

// partReader yields a message's leaf parts.
//
// It exists because mail.Reader.NextPart drops a part whose transfer encoding
// has no decoder: the layer beneath hands over an entity carrying the raw
// bytes, and the mail reader returns nil and the error instead, so the part is
// lost. ParseMessage already goes to some trouble to keep an undecodable whole
// message; a part nested in a multipart deserves the same.
//
// Everything else here is the walk the mail reader does, including its rule
// for telling an inline part from an attachment, which is a few lines and not
// worth losing bytes over.
type partReader struct {
	// single is a message that is not a multipart at all, and so is its own
	// only part. The mail reader wraps one in a synthetic multipart; handing
	// it over directly is the same thing with less ceremony.
	single *message.Entity

	stack []partLevel

	// alternatives counts the multipart/alternative containers seen so far,
	// to give each an identity.
	alternatives int
}

// partLevel is one multipart container on the way down to a leaf, with what
// its leaves inherit from it and from the containers around it.
type partLevel struct {
	mr          message.MultipartReader
	alternative int
	related     bool
}

// enter describes the level for a multipart nested in parent.
func (r *partReader) enter(e *message.Entity, mr message.MultipartReader, parent partLevel) partLevel {
	level := partLevel{mr: mr, alternative: parent.alternative, related: parent.related}
	switch mediaType, _, _ := e.Header.ContentType(); mediaType {
	case "multipart/alternative":
		// The outermost one decides: an alternative inside an alternative
		// is still part of the same choice.
		if level.alternative == 0 {
			r.alternatives++
			level.alternative = r.alternatives
		}
	case "multipart/related":
		level.related = true
	}
	return level
}

// maxPartDepth bounds nesting. Real mail goes three or four deep at most
// (mixed wrapping related wrapping alternative), while a boundary costs a
// dozen bytes, so without a limit a small hostile message could ask for a
// great many levels.
const maxPartDepth = 20

func newPartReader(e *message.Entity) *partReader {
	if mr := e.MultipartReader(); mr != nil {
		r := &partReader{}
		r.stack = []partLevel{r.enter(e, mr, partLevel{})}
		return r
	}
	return &partReader{single: e}
}

// next returns the next leaf part, io.EOF when there are none left, or a nil
// part with an error for one that could not be recovered at all.
func (r *partReader) next() (*messagePart, error) {
	if r.single != nil {
		e := r.single
		r.single = nil
		return &messagePart{header: e.Header, body: e.Body}, nil
	}

	for len(r.stack) > 0 {
		level := r.stack[len(r.stack)-1]

		e, err := level.mr.NextPart()
		if errors.Is(err, io.EOF) {
			r.stack = r.stack[:len(r.stack)-1]
			continue
		}
		if e == nil {
			// No entity to salvage: a boundary the reader could not make
			// sense of, rather than a body it could not decode.
			return nil, err
		}

		if nested := e.MultipartReader(); nested != nil {
			if len(r.stack) >= maxPartDepth {
				// Read past it rather than descending. Skipping the whole
				// subtree loses less than refusing the message.
				io.Copy(io.Discard, e.Body)
				return nil, fmt.Errorf("multipart nested deeper than %d levels", maxPartDepth)
			}
			r.stack = append(r.stack, r.enter(e, nested, level))
			continue
		}
		return &messagePart{
			header: e.Header, body: e.Body, err: err,
			alternative: level.alternative, related: level.related,
		}, nil
	}
	return nil, io.EOF
}

// isInlinePart reports whether a part is presented in the message rather
// than attached to it, by the rule go-message's mail reader uses: a stated
// disposition decides it, and text with none stated is inline.
func isInlinePart(h message.Header) bool {
	contentType, _, _ := h.ContentType()
	disposition, _, _ := h.ContentDisposition()

	return disposition == "inline" ||
		(disposition != "attachment" && strings.HasPrefix(contentType, "text/"))
}

// attachmentFilename names a part, preferring the disposition's filename over
// the content type's name, which RFC 2183 discourages but plenty of mail uses.
func attachmentFilename(h message.Header) string {
	if _, params, err := h.ContentDisposition(); err == nil {
		if filename := params["filename"]; filename != "" {
			return filename
		}
	}
	_, params, _ := h.ContentType()
	return params["name"]
}

// referencesFrom reads the References header out of a fetched header block.
// It exists because the IMAP envelope carries Message-ID and In-Reply-To but
// not References, which is the header that names a message's whole ancestry
// and so the one that reaches the far end of a thread.
func referencesFrom(headerBlock []byte) []string {
	// The block is headers and a blank line, so there is no body to fail on:
	// an error here means the headers themselves were unreadable, and there is
	// nothing to recover.
	e, err := message.Read(bytes.NewReader(headerBlock))
	if e == nil || err != nil {
		return nil
	}

	refs, err := mail.NewReader(e).Header.MsgIDList("References")
	if err != nil {
		return nil
	}
	return refs
}

// dateFrom reads the Date header out of a fetched header block, as the zero
// time when there is none or it cannot be read.
func dateFrom(headerBlock []byte) time.Time {
	e, err := message.Read(bytes.NewReader(headerBlock))
	if e == nil || err != nil {
		return time.Time{}
	}
	date, err := mail.NewReader(e).Header.Date()
	if err != nil {
		return time.Time{}
	}
	return date
}

// contentTypeFromFilename returns a MIME type based on file extension.
func contentTypeFromFilename(filename string) string {
	ct := mime.TypeByExtension(filepath.Ext(filename))
	if ct == "" {
		return "application/octet-stream"
	}
	return ct
}
