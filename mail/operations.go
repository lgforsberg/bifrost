package mail

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
)

// Send composes a message, delivers it via SMTP, and optionally saves to Sent.
// A failure to file the Sent copy is reported in the result, not returned: the
// message is already delivered by then.
func Send(ctx context.Context, account AccountConfig, imap *IMAPClient, opts SendOptions, saveToSent bool, logger *slog.Logger) (SendResult, error) {
	// Pinned up front so the delivered bytes and the archived Sent copy, which
	// are composed separately, share one Message-ID.
	if opts.MessageID == "" {
		opts.MessageID = messageIDFor(opts.From.Address)
	}
	result := SendResult{MessageID: opts.MessageID}

	composed, err := ComposeMessage(opts)
	if err != nil {
		return result, fmt.Errorf("composing message: %w", err)
	}

	recipients := collectRecipients(opts)
	if len(recipients) == 0 {
		return result, fmt.Errorf("no recipients specified: %w", ErrInvalidConfig)
	}
	if err := SmtpDeliver(ctx, account, opts.From.Address, composed, recipients, logger); err != nil {
		return result, err
	}

	if saveToSent && imap != nil {
		result.Warnings = append(result.Warnings, appendToSent(ctx, imap, opts, composed)...)
	}

	return result, nil
}

// appendToSent files a copy of a delivered message in the Sent folder and
// describes anything that went wrong instead of failing, since nothing here
// can un-send the message. The archived copy keeps the Bcc header that the
// delivered bytes omit, so the sender retains a record of who was blind-copied.
func appendToSent(ctx context.Context, imap *IMAPClient, opts SendOptions, delivered []byte) []string {
	sentFolder, err := imap.FindSpecialFolder(ctx, "\\Sent")
	if err != nil {
		return []string{fmt.Sprintf("message was delivered, but no Sent folder was found to file a copy in: %v", err)}
	}

	var warnings []string
	archived := delivered
	if len(opts.Bcc) > 0 {
		withBcc, err := composeMessage(opts, true)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("the copy filed in %s does not record the Bcc recipients: %v", sentFolder, err))
		} else {
			archived = withBcc
		}
	}

	if _, err := imap.AppendMessage(ctx, sentFolder, archived, []string{"\\Seen"}); err != nil {
		warnings = append(warnings, fmt.Sprintf("message was delivered, but the copy could not be filed in %s: %v", sentFolder, err))
	}
	return warnings
}

// BuildReply constructs SendOptions for a reply to the given message.
// No I/O — returns SendOptions for Send().
func BuildReply(account AccountConfig, original *Message, body string, replyAll bool, quoteOriginal bool) SendOptions {
	inReplyTo, references := BuildReplyHeaders(original)

	to, cc := replyRecipients(account, original, replyAll)

	textBody := body
	if quoteOriginal {
		textBody = body + QuoteBody(original)
	}

	return SendOptions{
		From:       Address{Name: account.DisplayName, Address: account.Address},
		To:         to,
		Cc:         cc,
		Subject:    ReplySubject(original.Subject),
		TextBody:   textBody,
		InReplyTo:  inReplyTo,
		References: references,
	}
}

// BuildReplyHTML is BuildReply for an answer that has an HTML version. Both
// parts of the result hold the answer followed by the quoted original.
//
// An answer given only as HTML gets its plain-text version here, before the
// quote is added. Left to composing it would not get one: by then the quote
// has made the plain-text part non-empty, and that part would go out holding
// the original message and none of the answer.
//
// With no htmlBody this is BuildReply.
func BuildReplyHTML(account AccountConfig, original *Message, textBody, htmlBody string, replyAll bool, quoteOriginal bool) SendOptions {
	if htmlBody == "" {
		return BuildReply(account, original, textBody, replyAll, quoteOriginal)
	}
	if textBody == "" {
		textBody = htmlToText(htmlBody)
	}

	opts := BuildReply(account, original, textBody, replyAll, quoteOriginal)
	opts.HTMLBody = htmlBody
	if quoteOriginal {
		opts.HTMLBody += QuoteBodyHTML(original)
	}
	return opts
}

// BuildForwardHTML is BuildForward for a note that has an HTML version. As
// in BuildReplyHTML, a note given only as HTML is put into the plain-text
// part as well, ahead of the forwarded message. With no htmlBody this is
// BuildForward.
func BuildForwardHTML(account AccountConfig, original *Message, to []Address, textBody, htmlBody string) SendOptions {
	if htmlBody == "" {
		return BuildForward(account, original, to, textBody)
	}
	if textBody == "" {
		textBody = htmlToText(htmlBody)
	}

	opts := BuildForward(account, original, to, textBody)
	// A forward always carries the original, so the HTML part does too.
	opts.HTMLBody = htmlBody + QuoteBodyHTML(original)
	return opts
}

// replyTargets is where a reply is addressed. Reply-To wins when the sender
// set one, which is how mailing lists route answers back to the list and how
// send-as setups keep them off the mailbox that did the sending. It is a list,
// so all of it is honoured.
func replyTargets(original *Message) []Address {
	if len(original.ReplyTo) > 0 {
		return append([]Address(nil), original.ReplyTo...)
	}
	return []Address{original.From}
}

// replyRecipients works out who a reply goes to. A plain reply goes to the
// reply targets. Reply-all adds everyone the original was addressed to, in
// To and Cc as they were, and leaves the replying account out.
//
// One set covers every list, so nobody is addressed twice however the
// original named them. Addresses are compared as written, ignoring case:
// support+billing@ and support+shipping@ are different recipients and both
// get the reply. An entry with no address in it, which is what is left of an
// address group's markers, is nobody and is skipped.
func replyRecipients(account AccountConfig, original *Message, replyAll bool) (to, cc []Address) {
	seen := make(map[string]bool)
	add := func(list []Address, a Address, skipSelf bool) []Address {
		key := strings.ToLower(strings.TrimSpace(a.Address))
		if key == "" || seen[key] {
			return list
		}
		if skipSelf && isOwnAddress(account.Address, a.Address) {
			return list
		}
		seen[key] = true
		return append(list, a)
	}

	targets := replyTargets(original)
	if !replyAll {
		for _, a := range targets {
			to = add(to, a, false)
		}
		return to, nil
	}

	for _, a := range targets {
		to = add(to, a, true)
	}
	for _, a := range original.To {
		to = add(to, a, true)
	}
	for _, a := range original.Cc {
		cc = add(cc, a, true)
	}

	// Replying to all on one's own sent mail leaves the reply targets empty
	// once the account is taken out, and the original recipients carry it.
	// If they were only ever copied, they are who the reply is to.
	if len(to) == 0 && len(cc) > 0 {
		to, cc = cc, nil
	}
	// And if there was nobody else at all, a note to oneself, the reply goes
	// where a plain one would.
	if len(to) == 0 {
		for _, a := range targets {
			to = add(to, a, false)
		}
	}
	return to, cc
}

// isOwnAddress reports whether candidate is the account's own address. A
// tagged form of it counts, me+lists@ for me@, since that is the same
// mailbox. The reverse is not assumed: an account that is itself configured
// with a tag, team+one@, is one of several behind that name, and team+two@
// is somebody else.
func isOwnAddress(own, candidate string) bool {
	own = strings.ToLower(strings.TrimSpace(own))
	candidate = strings.ToLower(strings.TrimSpace(candidate))
	if own == "" || candidate == "" {
		return false
	}
	if candidate == own {
		return true
	}
	return NormalizeAddressLower(own) == own && NormalizeAddressLower(candidate) == own
}

// BuildForward constructs SendOptions for forwarding a message.
// Carries original attachments. No I/O.
func BuildForward(account AccountConfig, original *Message, to []Address, body string) SendOptions {
	var textBody string
	if body != "" {
		textBody = body + "\n"
	}
	textBody += QuoteBody(original)

	return SendOptions{
		From:        Address{Name: account.DisplayName, Address: account.Address},
		To:          to,
		Subject:     ForwardSubject(original.Subject),
		TextBody:    textBody,
		Attachments: original.Attachments,
	}
}

// Archive moves messages to the server's archive folder. The \Archive
// special-use attribute decides where that is; only when the server advertises
// nothing does this fall back to a folder literally named Archive, creating it
// if needed. Batch UIDs.
func Archive(ctx context.Context, imap *IMAPClient, folder string, uids []uint32) error {
	// Checked here as well as in MoveMessages so that a bad UID does not get
	// as far as creating the destination folder.
	if err := checkUIDs(uids...); err != nil {
		return err
	}
	target, err := resolveOrCreate(ctx, imap, "\\Archive", "Archive")
	if err != nil {
		return err
	}
	return imap.MoveMessages(ctx, uids, folder, target)
}

// resolveOrCreate names the folder for a special-use attribute and makes sure
// it is there. A name the server listed exists by definition; a configured
// override or a fallback guess may not, and the commands that use this create
// their destination rather than refusing to file anything.
func resolveOrCreate(ctx context.Context, imap *IMAPClient, attr, fallback string) (string, error) {
	name := imap.config.SpecialFolderOverride(attr)
	if name == "" {
		resolved, err := imap.FindSpecialFolder(ctx, attr)
		if err == nil {
			return resolved, nil
		}
		// The fallback is for a server that has no such folder. One that
		// could not be asked may well have it under another name, and
		// creating a second one beside it files mail where nobody looks.
		if !errors.Is(err, ErrNotFound) {
			return "", fmt.Errorf("finding the %s folder: %w", attr, err)
		}
		// Where this server keeps folders, which on some is under the
		// inbox and nowhere else.
		if name, err = imap.placeFolder(ctx, fallback); err != nil {
			return "", fmt.Errorf("finding where the %s folder goes: %w", attr, err)
		}
	}

	if err := imap.EnsureFolder(ctx, name); err != nil {
		return "", fmt.Errorf("ensuring folder %q for %s: %w", name, attr, err)
	}
	return name, nil
}

// TrashMessages moves messages to the server's Trash folder, which is what
// deleting mail normally means: recoverable until the trash is emptied. Trash
// is created if the server advertises none. Messages already in Trash have
// nowhere further to go and are expunged instead, in which case movedTo is
// empty. Batch UIDs.
func TrashMessages(ctx context.Context, imap *IMAPClient, folder string, uids []uint32) (movedTo string, err error) {
	if err := checkUIDs(uids...); err != nil {
		return "", err
	}
	trash, err := resolveOrCreate(ctx, imap, "\\Trash", "Trash")
	if err != nil {
		return "", err
	}

	// Compared exactly: "trash" beside the server's "Trash" is an ordinary
	// folder, and what is deleted from it should still be recoverable.
	if sameFolder(folder, trash) {
		return "", imap.DeleteMessages(ctx, folder, uids)
	}
	return trash, imap.MoveMessages(ctx, uids, folder, trash)
}

// SaveDraft composes a message and saves it to the Drafts folder with \Draft flag.
// Extra keywords (e.g. KeywordPendingApproval) are stored as additional IMAP flags.
//
// The UID returned is the draft's. A server without UIDPLUS does not report
// it on saving, so there the draft is looked up again by its Message-ID. If
// even that finds nothing the UID is 0 with a nil error, meaning saved but
// unidentified: a caller replacing an older draft must then leave the older
// one alone, since it cannot name what replaced it.
//
// With keywords, the saved draft is read back to confirm it carries them.
// If it does not, or that cannot be established, the error wraps
// ErrKeywordNotStored and the draft is removed again where it can be. A UID
// returned together with that error is a draft that was left behind without
// its keywords.
func SaveDraft(ctx context.Context, imap *IMAPClient, opts SendOptions, keywords ...string) (uint32, error) {
	// Pinned before composing so the draft can be found again by it.
	if opts.MessageID == "" {
		opts.MessageID = messageIDFor(opts.From.Address)
	}

	// A stored draft keeps the Bcc header so the server-side copy records the
	// full recipient list.
	composed, err := composeMessage(opts, true)
	if err != nil {
		return 0, fmt.Errorf("composing draft: %w", err)
	}

	draftsFolder, err := resolveOrCreate(ctx, imap, "\\Drafts", "Drafts")
	if err != nil {
		return 0, err
	}

	flags := []string{"\\Draft", "\\Seen"}
	flags = append(flags, keywords...)

	uid, err := imap.AppendMessage(ctx, draftsFolder, composed, flags)
	if err != nil {
		return 0, fmt.Errorf("saving draft: %w", err)
	}
	if uid == 0 {
		// The draft is saved; failing to find it is not a failure to save it.
		found, err := imap.findByMessageID(ctx, draftsFolder, opts.MessageID)
		if err != nil {
			imap.logger.Debug("looking up the saved draft", "folder", draftsFolder, "error", err)
		} else {
			uid = found
		}
	}
	if len(keywords) == 0 {
		return uid, nil
	}
	return confirmKeywords(ctx, imap, draftsFolder, uid, keywords)
}

// confirmKeywords reads the flags of a draft just saved and checks that the
// keywords it was saved with are on it. A server that does not store a
// keyword accepts the message all the same, so asking for one is no proof of
// having it, and the one keyword used here says "do not send this yet".
//
// A draft that cannot be shown to carry its keywords is removed again, so
// that what is left is either the draft as asked for or no draft. Where it
// cannot be removed, the error says where it is.
func confirmKeywords(ctx context.Context, imap *IMAPClient, folder string, uid uint32, keywords []string) (uint32, error) {
	wanted := strings.Join(keywords, ", ")
	if uid == 0 {
		return 0, fmt.Errorf(
			"the draft was saved in %s, but could not be found again to confirm that it is marked %s; treat it as unmarked: %w",
			folder, wanted, ErrKeywordNotStored)
	}

	var problem string
	flags, err := imap.FetchFlags(ctx, folder, uid)
	if err != nil {
		problem = fmt.Sprintf("could not confirm that the draft is marked %s (%v)", wanted, err)
	} else {
		var missing []string
		for _, k := range keywords {
			if !HasKeyword(flags, k) {
				missing = append(missing, k)
			}
		}
		if len(missing) == 0 {
			return uid, nil
		}
		problem = fmt.Sprintf("the server saved the draft without %s", strings.Join(missing, ", "))
	}

	if err := imap.DeleteMessage(ctx, folder, uid); err != nil {
		return uid, fmt.Errorf("%s, and the unmarked draft is still in %s as uid %d (%v): %w",
			problem, folder, uid, err, ErrKeywordNotStored)
	}
	return 0, fmt.Errorf("%s, so the draft was not kept: %w", problem, ErrKeywordNotStored)
}

// SendDraftOptions carries the choices SendDraft cannot infer. It exists so
// this can grow without disturbing SendDraft's signature, which is published.
type SendDraftOptions struct {
	// SaveToSent files a copy in Sent after delivery, the same choice Send
	// takes as an argument. SendDraft, which predates this, always does.
	SaveToSent bool

	// Force sends a draft that is still marked KeywordPendingApproval.
	// Without it such a draft is refused with ErrPendingApproval. Set it
	// when approval is the reason for sending, or when the caller has
	// decided that none is needed.
	Force bool

	// Folder is the folder the draft is in. Empty means the account's
	// drafts folder, looked up now. A caller that has already looked it up,
	// to list the drafts or to check one, passes the same name here so that
	// what it looked at and what is sent cannot be in different folders.
	Folder string
}

// SendDraft delivers a draft and files a copy in Sent. Use
// SendDraftWithOptions to decide that second part, or to send a draft that
// is marked as awaiting approval.
func SendDraft(ctx context.Context, account AccountConfig, imap *IMAPClient, uid uint32, logger *slog.Logger) (SendResult, error) {
	return SendDraftWithOptions(ctx, account, imap, uid, SendDraftOptions{SaveToSent: true}, logger)
}

// SendDraftWithOptions delivers the draft at uid, removes it from Drafts, and
// files a copy in Sent if asked to.
//
// Two kinds of draft are refused before anything is delivered, and stay
// where they are: one still marked KeywordPendingApproval, unless Force is
// set (ErrPendingApproval), and one that could not be read in full
// (ErrDraftIncomplete).
//
// Steps after delivery are reported as warnings rather than errors: the
// message has gone out either way, and failing the call would invite a retry
// and a second copy.
func SendDraftWithOptions(ctx context.Context, account AccountConfig, imap *IMAPClient, uid uint32, sendOpts SendDraftOptions, logger *slog.Logger) (SendResult, error) {
	// One folder for everything that follows: the approval check, the
	// message that is sent, and the draft that is removed.
	draftsFolder := sendOpts.Folder
	if draftsFolder == "" {
		var err error
		if draftsFolder, err = imap.DraftsFolder(ctx); err != nil {
			return SendResult{}, err
		}
	}

	msg, err := imap.FetchMessage(ctx, draftsFolder, uid, true)
	if err != nil {
		return SendResult{}, fmt.Errorf("fetching draft: %w", err)
	}

	// Checked on the flags that came with the message, so what is examined
	// and what is sent are one and the same draft.
	if !sendOpts.Force && HasKeyword(msg.Flags, KeywordPendingApproval) {
		return SendResult{}, fmt.Errorf("draft %d in %s is awaiting approval: %w", uid, draftsFolder, ErrPendingApproval)
	}

	// What goes out is rebuilt from what was read, and the draft is removed
	// once it has gone. Anything the reading lost would be lost for good, so
	// a draft that was not read in full stays where it is, unsent.
	if len(msg.Warnings) > 0 {
		return SendResult{}, fmt.Errorf("%w (%s); it was not sent and is still in %s",
			ErrDraftIncomplete, strings.Join(msg.Warnings, "; "), draftsFolder)
	}

	// Re-compose from the parsed draft to ensure well-formed output. The
	// Message-ID is pinned here so the delivered bytes and the archived Sent
	// copy, which are composed separately, share one identity.
	opts := SendOptions{
		From:        msg.From,
		To:          msg.To,
		Cc:          msg.Cc,
		Bcc:         msg.Bcc,
		Subject:     msg.Subject,
		TextBody:    msg.TextBody,
		HTMLBody:    msg.HTMLBody,
		Attachments: msg.Attachments,
		InReplyTo:   msg.InReplyTo,
		References:  msg.References,
		MessageID:   messageIDFor(msg.From.Address),
	}

	result := SendResult{MessageID: opts.MessageID}

	composed, err := ComposeMessage(opts)
	if err != nil {
		return result, fmt.Errorf("composing draft for send: %w", err)
	}

	recipients := collectRecipients(opts)
	if len(recipients) == 0 {
		return result, fmt.Errorf("draft has no recipients: %w", ErrInvalidConfig)
	}
	if err := SmtpDeliver(ctx, account, opts.From.Address, composed, recipients, logger); err != nil {
		return result, err
	}

	if err := imap.DeleteMessage(ctx, draftsFolder, uid); err != nil {
		result.Warnings = append(result.Warnings,
			fmt.Sprintf("message was sent, but the draft is still in %s: %v", draftsFolder, err))
	}

	if sendOpts.SaveToSent {
		result.Warnings = append(result.Warnings, appendToSent(ctx, imap, opts, composed)...)
	}

	return result, nil
}

// collectRecipients is the SMTP envelope: every address in To, Cc and Bcc,
// once each.
func collectRecipients(opts SendOptions) []string {
	seen := make(map[string]bool)
	var recipients []string
	for _, lists := range [][]Address{opts.To, opts.Cc, opts.Bcc} {
		for _, a := range lists {
			// An entry with no address is not a recipient, and handing
			// the server an empty one fails the whole delivery.
			addr := strings.ToLower(strings.TrimSpace(a.Address))
			if addr != "" && !seen[addr] {
				seen[addr] = true
				recipients = append(recipients, strings.TrimSpace(a.Address))
			}
		}
	}
	return recipients
}
