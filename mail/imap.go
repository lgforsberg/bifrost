package mail

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"mime"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	"github.com/emersion/go-message/charset"
)

// IMAPClient is one connection to one account's mailbox.
//
// Its methods may be called from several goroutines: each holds the
// connection for as long as it needs the mailbox it selected, and the others
// wait. That keeps one call's commands out of another call's folder. It does
// not make a client something to share between requests: everything queues
// behind the slowest call, and the functions built from several calls (Send,
// SendDraft, Archive and the rest) let other calls in between their steps.
// Use one client for one piece of work, and connect another for work that is
// to run at the same time.
type IMAPClient struct {
	config AccountConfig
	logger *slog.Logger
	client *imapclient.Client

	// op is held for the length of one operation: from selecting a mailbox
	// to the last command that depends on it being the selected one.
	op sync.Mutex

	// release stops the watcher that drops the connection on cancellation.
	release func()

	// namespace is the prefix the server said personal folders go under,
	// once it has been asked. Read and written with op held.
	namespace      string
	namespaceKnown bool
}

func NewIMAPClient(config AccountConfig, logger *slog.Logger) *IMAPClient {
	return &IMAPClient{config: config, logger: logger}
}

func (c *IMAPClient) Connect(ctx context.Context) error {
	host := c.config.IMAPHost
	addr := net.JoinHostPort(host, strconv.Itoa(c.config.IMAPPort))
	c.logger.Debug("connecting to IMAP", "addr", addr, "encryption", c.config.IMAPEncryption)

	conn, err := dial(ctx, host, c.config.IMAPPort, c.config.IMAPEncryption, c.config.Timeout)
	if err != nil {
		return err
	}
	// Watch from here rather than after login, so an interrupt lands during the
	// handshake too.
	release := closeOnCancel(ctx, conn)

	opts := &imapclient.Options{
		TLSConfig: tlsConfigFor(host),
		// The server hands envelope fields over still in RFC 2047 form and
		// the client decodes them. Its default decoder knows UTF-8, Latin-1
		// and ASCII only; this one adds the charsets older mail is written
		// in, windows-1252 and the rest of ISO-8859 among them, so those
		// subjects and names are not shown as raw encoded words.
		WordDecoder: &mime.WordDecoder{CharsetReader: charset.Reader},
	}
	var client *imapclient.Client
	if c.config.IMAPEncryption == "starttls" {
		client, err = imapclient.NewStartTLS(conn, opts)
		if err != nil {
			release()
			conn.Close()
			return fmt.Errorf("starttls %s: %w: %w", addr, err, ErrConnectionFailed)
		}
	} else {
		client = imapclient.New(conn, opts)
	}

	username := c.config.EffectiveUsername()
	if err := c.authenticate(ctx, client, username); err != nil {
		release()
		client.Close()
		return err
	}

	c.logger.Debug("IMAP connected and authenticated", "user", username)
	c.client = client
	c.release = release
	return nil
}

// authenticate presents the account's credentials: a SASL exchange when the
// account asks for a token mechanism, LOGIN otherwise.
func (c *IMAPClient) authenticate(ctx context.Context, client *imapclient.Client, username string) error {
	mechanism, saslClient, err := c.config.saslExchange(ctx)
	if err != nil {
		return err
	}

	if saslClient == nil {
		return classifyIMAPAuthError(username, client.Login(username, c.config.Password).Wait(), "")
	}

	// Asking first turns a refusal into a sentence that says why. A server
	// that never offered the mechanism produces the same "authentication
	// failed" as a token with the wrong scope, and the two are fixed in
	// entirely different places.
	if offered := client.Caps().AuthMechanisms(); !mechanismOffered(mechanism, offered) {
		return fmt.Errorf("IMAP server does not offer %s, only %s: %w",
			mechanism, strings.Join(offered, ", "), ErrAuthFailed)
	}

	c.logger.Debug("authenticating over SASL", "mechanism", mechanism, "user", username)
	return classifyIMAPAuthError(username, client.Authenticate(saslClient), saslFailureDetail(saslClient))
}

// classifyIMAPAuthError maps a failed sign-in onto a sentinel, and passes on
// anything the mechanism itself learned about the refusal.
func classifyIMAPAuthError(username string, err error, detail string) error {
	if err == nil {
		return nil
	}
	// The server refusing the credentials is an auth failure; the exchange
	// breaking part way through is not, and saying so sends the caller off
	// checking a password that was never the problem.
	if !isStatusResponse(err) {
		return fmt.Errorf("login as %s: %w: %w", username, err, ErrConnectionFailed)
	}
	if detail != "" {
		return fmt.Errorf("login as %s: %w (server said: %s): %w", username, err, detail, ErrAuthFailed)
	}
	return fmt.Errorf("login as %s: %w: %w", username, err, ErrAuthFailed)
}

// begin starts one operation on the connection: it refuses a context that is
// already done, and makes the caller the only operation on the connection
// until the function it returns is called.
//
// A connection has one selected mailbox, and UIDs mean something only inside
// it. An operation is therefore a SELECT and the commands that follow it,
// taken together: were two of them to interleave, the second's SELECT would
// send the first's STORE or EXPUNGE to a different folder, where the same
// UIDs are other messages. The IMAP library serializes single commands, which
// does not prevent that.
//
// Every method that sends commands calls this first and holds the connection
// for as long as it needs the mailbox it selected. Methods that only call
// other methods do not, and must not: the lock is not reentrant.
//
// The context is consulted here and again before each later step that
// changes something, not while a command is in flight: a command that has
// been sent is waited for, so that what is reported is what happened. What
// bounds a server that stops answering is the account's timeout, and the
// context given to Connect, which drops the connection when it ends.
func (c *IMAPClient) begin(ctx context.Context) (done func(), err error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c.op.Lock()
	// The wait for another call may have outlasted the caller's patience.
	if err := ctx.Err(); err != nil {
		c.op.Unlock()
		return nil, err
	}
	return c.op.Unlock, nil
}

// Close logs out and closes the connection. It does not wait for an
// operation in progress on another goroutine.
func (c *IMAPClient) Close() error {
	if c.release != nil {
		c.release()
		c.release = nil
	}
	if c.client == nil {
		return nil
	}
	if err := c.client.Logout().Wait(); err != nil {
		c.client.Close()
		return err
	}
	return c.client.Close()
}

func (c *IMAPClient) ListFolders(ctx context.Context) ([]Folder, error) {
	done, err := c.begin(ctx)
	if err != nil {
		return nil, err
	}
	defer done()

	c.logger.Debug("listing folders")
	mailboxes, err := c.client.List("", "*", nil).Collect()
	if err != nil {
		return nil, fmt.Errorf("LIST: %w", err)
	}

	folders := make([]Folder, 0, len(mailboxes))
	for _, mbox := range mailboxes {
		attrs := make([]string, len(mbox.Attrs))
		for i, a := range mbox.Attrs {
			attrs[i] = string(a)
		}
		folders = append(folders, Folder{
			Name:       mbox.Mailbox,
			Delimiter:  string(mbox.Delim),
			Attributes: attrs,
		})
	}
	return folders, nil
}

func (c *IMAPClient) ListEnvelopes(ctx context.Context, folder string, limit, offset int) ([]Envelope, error) {
	page, err := c.ListEnvelopePage(ctx, folder, limit, offset)
	if err != nil {
		return nil, err
	}
	return page.Messages, nil
}

// ListEnvelopePage is ListEnvelopes plus the folder's message count, which
// SELECT reports anyway. Without it a caller cannot tell a full page from the
// last one.
func (c *IMAPClient) ListEnvelopePage(ctx context.Context, folder string, limit, offset int) (EnvelopePage, error) {
	done, err := c.begin(ctx)
	if err != nil {
		return EnvelopePage{}, err
	}
	defer done()

	c.logger.Debug("listing envelopes", "folder", folder, "limit", limit, "offset", offset)

	mbox, err := c.client.Select(folder, nil).Wait()
	if err != nil {
		if isNoSuchMailbox(err) {
			return EnvelopePage{}, fmt.Errorf("folder %q: %w", folder, ErrNotFound)
		}
		return EnvelopePage{}, fmt.Errorf("SELECT %s: %w", folder, err)
	}

	total := mbox.NumMessages
	page := EnvelopePage{Total: total, Limit: limit, Offset: offset, Messages: []Envelope{}}

	if total == 0 || limit <= 0 {
		return page, nil
	}

	end := int(total) - offset
	if end <= 0 {
		return page, nil
	}
	start := end - limit + 1
	if start < 1 {
		start = 1
	}

	seqSet := new(imap.SeqSet)
	seqSet.AddRange(uint32(start), uint32(end))

	fetchOpts := &imap.FetchOptions{
		Envelope:   true,
		Flags:      true,
		UID:        true,
		RFC822Size: true,
	}

	messages, err := c.client.Fetch(*seqSet, fetchOpts).Collect()
	if err != nil {
		return EnvelopePage{}, fmt.Errorf("FETCH envelopes: %w", err)
	}

	// Return newest-first
	envelopes := make([]Envelope, 0, len(messages))
	for i := len(messages) - 1; i >= 0; i-- {
		envelopes = append(envelopes, imapEnvelopeToEnvelope(messages[i], folder))
	}
	page.Messages = envelopes
	return page, nil
}

// FolderStatus asks the server how much a folder holds. STATUS does not
// select the mailbox and returns no message data, so this is the cheap way to
// ask "how many unread?" rather than listing envelopes and counting them.
func (c *IMAPClient) FolderStatus(ctx context.Context, folder string) (FolderStatus, error) {
	done, err := c.begin(ctx)
	if err != nil {
		return FolderStatus{}, err
	}
	defer done()

	c.logger.Debug("reading folder status", "folder", folder)

	data, err := c.client.Status(folder, &imap.StatusOptions{
		NumMessages: true,
		NumUnseen:   true,
		UIDNext:     true,
		UIDValidity: true,
	}).Wait()
	if err != nil {
		if isNoSuchMailbox(err) {
			return FolderStatus{}, fmt.Errorf("folder %q: %w", folder, ErrNotFound)
		}
		return FolderStatus{}, fmt.Errorf("STATUS %s: %w", folder, err)
	}

	return FolderStatus{
		Name:        folder,
		Total:       data.NumMessages,
		Unseen:      data.NumUnseen,
		UIDNext:     uint32(data.UIDNext),
		UIDValidity: data.UIDValidity,
	}, nil
}

func (c *IMAPClient) FetchMessage(ctx context.Context, folder string, uid uint32, peek bool) (*Message, error) {
	done, err := c.begin(ctx)
	if err != nil {
		return nil, err
	}
	defer done()

	source, env, err := c.fetchSource(ctx, folder, uid, peek)
	if err != nil {
		return nil, err
	}

	parsed, err := ParseMessage(bytes.NewReader(source))
	if err != nil {
		return nil, fmt.Errorf("parsing message uid %d: %w", uid, err)
	}
	parsed.Envelope = env
	// Message has a Folder of its own, which hides the envelope's in Go and
	// in JSON alike, so both are filled.
	parsed.Folder = env.Folder
	return parsed, nil
}

// FetchRaw returns the message exactly as the server holds it, RFC 822 source
// and all. Nothing is parsed, which is the point: it archives as a .eml, it
// forwards whole, and when a message will not parse it is the only view that
// cannot be wrong about what arrived.
func (c *IMAPClient) FetchRaw(ctx context.Context, folder string, uid uint32, peek bool) ([]byte, error) {
	done, err := c.begin(ctx)
	if err != nil {
		return nil, err
	}
	defer done()

	source, _, err := c.fetchSource(ctx, folder, uid, peek)
	return source, err
}

// fetchSource pulls one message's bytes along with the server's own envelope,
// which is the part FetchMessage trusts over anything it parses itself.
func (c *IMAPClient) fetchSource(ctx context.Context, folder string, uid uint32, peek bool) ([]byte, Envelope, error) {
	c.logger.Debug("fetching message", "folder", folder, "uid", uid, "peek", peek)

	if err := checkUIDs(uid); err != nil {
		return nil, Envelope{}, err
	}

	if _, err := c.client.Select(folder, nil).Wait(); err != nil {
		return nil, Envelope{}, fmt.Errorf("SELECT %s: %w", folder, err)
	}

	// A fetch that does not peek marks the message read, which is a change.
	if err := ctx.Err(); err != nil {
		return nil, Envelope{}, err
	}

	bodySection := &imap.FetchItemBodySection{
		Peek: peek,
	}
	fetchOpts := &imap.FetchOptions{
		Envelope:    true,
		Flags:       true,
		UID:         true,
		RFC822Size:  true,
		BodySection: []*imap.FetchItemBodySection{bodySection},
	}

	uidSet := imap.UIDSetNum(imap.UID(uid))
	messages, err := c.client.Fetch(uidSet, fetchOpts).Collect()
	if err != nil {
		return nil, Envelope{}, fmt.Errorf("FETCH uid %d: %w", uid, err)
	}
	if len(messages) == 0 {
		return nil, Envelope{}, fmt.Errorf("message uid %d in %s: %w", uid, folder, ErrNotFound)
	}

	msg := messages[0]

	// Find the body section data in the buffer
	var body []byte
	for _, bs := range msg.BodySection {
		body = bs.Bytes
		break
	}
	if body == nil {
		return nil, Envelope{}, fmt.Errorf("no body returned for uid %d: %w", uid, ErrNotFound)
	}

	return body, imapEnvelopeToEnvelope(msg, folder), nil
}

// DeleteMessages removes messages for good: it marks them \Deleted and
// expunges exactly those UIDs. That takes UID EXPUNGE (UIDPLUS, or IMAP4rev2).
// A server without it is refused before anything is marked, because the only
// other way to finish is a plain EXPUNGE, which would also remove whatever
// else in the folder happens to be marked, and stopping half way would leave
// these messages armed for the next client that expunges.
func (c *IMAPClient) DeleteMessages(ctx context.Context, folder string, uids []uint32) error {
	done, err := c.begin(ctx)
	if err != nil {
		return err
	}
	defer done()

	c.logger.Debug("deleting messages", "folder", folder, "uids", uids)

	if err := checkUIDs(uids...); err != nil {
		return err
	}

	if !c.client.Caps().Has(imap.CapUIDPlus) {
		return fmt.Errorf("deleting single messages from %s needs UID EXPUNGE, which this server does not offer: %w", folder, ErrUnsupported)
	}

	if _, err := c.client.Select(folder, nil).Wait(); err != nil {
		return fmt.Errorf("SELECT %s: %w", folder, err)
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("nothing in %s was deleted: %w", folder, err)
	}
	return c.expungeUIDs(toUIDSet(uids))
}

// expungeUIDs marks the given messages of the selected folder \Deleted and
// expunges them and nothing else. The caller has checked for UID EXPUNGE, and
// for a context that is done.
//
// It takes no context on purpose. Once the messages are marked, stopping is
// the worse outcome: they would stay marked, and be removed by whichever
// client expunges that folder next.
func (c *IMAPClient) expungeUIDs(uidSet imap.UIDSet) error {
	storeFlags := &imap.StoreFlags{
		Op:     imap.StoreFlagsAdd,
		Flags:  []imap.Flag{imap.FlagDeleted},
		Silent: true,
	}
	if err := c.client.Store(uidSet, storeFlags, nil).Close(); err != nil {
		return fmt.Errorf("STORE +\\Deleted: %w", err)
	}

	expungeCmd := c.client.UIDExpunge(uidSet)
	for expungeCmd.Next() != 0 {
	}
	if err := expungeCmd.Close(); err != nil {
		return fmt.Errorf("the messages are marked \\Deleted but were not removed: UID EXPUNGE: %w", err)
	}
	return nil
}

func (c *IMAPClient) DeleteMessage(ctx context.Context, folder string, uid uint32) error {
	return c.DeleteMessages(ctx, folder, []uint32{uid})
}

// MoveMessages moves messages from one folder to another. A server with MOVE
// does it in one atomic command. One without gets the three steps MOVE stands
// for, each waited on before the next is sent: copy, and only once the copy
// is known to have worked, mark the originals \Deleted and expunge exactly
// those. So a destination that is missing or full fails the move with the
// originals untouched.
//
// The last step takes UID EXPUNGE. A server with neither that nor MOVE is
// refused before anything is sent, with ErrUnsupported: finishing there would
// mean a plain EXPUNGE, which removes every message in the folder that anyone
// has marked \Deleted.
func (c *IMAPClient) MoveMessages(ctx context.Context, uids []uint32, from, to string) error {
	done, err := c.begin(ctx)
	if err != nil {
		return err
	}
	defer done()

	c.logger.Debug("moving messages", "from", from, "to", to, "uids", uids)

	if err := checkUIDs(uids...); err != nil {
		return err
	}

	caps := c.client.Caps()
	hasMove := caps.Has(imap.CapMove)
	if !hasMove && !caps.Has(imap.CapUIDPlus) {
		return fmt.Errorf("moving messages out of %s needs MOVE or UID EXPUNGE, and this server offers neither: %w", from, ErrUnsupported)
	}

	if _, err := c.client.Select(from, nil).Wait(); err != nil {
		return fmt.Errorf("SELECT %s: %w", from, err)
	}

	if err := ctx.Err(); err != nil {
		return fmt.Errorf("nothing was moved out of %s: %w", from, err)
	}

	uidSet := toUIDSet(uids)
	if hasMove {
		if _, err := c.client.Move(uidSet, to).Wait(); err != nil {
			return fmt.Errorf("MOVE to %s: %w", to, err)
		}
		return nil
	}

	// imapclient.Client.Move has a fallback of its own for this case, but it
	// writes COPY, STORE and EXPUNGE to the wire before reading the answer to
	// the first, so it is not used.
	if _, err := c.client.Copy(uidSet, to).Wait(); err != nil {
		return fmt.Errorf("COPY to %s: %w", to, err)
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("messages were copied to %s, but the originals are still in %s: %w", to, from, err)
	}
	if err := c.expungeUIDs(uidSet); err != nil {
		return fmt.Errorf("messages were copied to %s, but the originals are still in %s: %w", to, from, err)
	}
	return nil
}

func (c *IMAPClient) MoveMessage(ctx context.Context, uid uint32, from, to string) error {
	return c.MoveMessages(ctx, []uint32{uid}, from, to)
}

func (c *IMAPClient) MarkReadBatch(ctx context.Context, folder string, uids []uint32) error {
	return c.storeFlags(ctx, folder, uids, imap.StoreFlagsAdd, imap.FlagSeen)
}

func (c *IMAPClient) MarkRead(ctx context.Context, folder string, uid uint32) error {
	return c.MarkReadBatch(ctx, folder, []uint32{uid})
}

func (c *IMAPClient) MarkUnreadBatch(ctx context.Context, folder string, uids []uint32) error {
	return c.storeFlags(ctx, folder, uids, imap.StoreFlagsDel, imap.FlagSeen)
}

func (c *IMAPClient) MarkUnread(ctx context.Context, folder string, uid uint32) error {
	return c.MarkUnreadBatch(ctx, folder, []uint32{uid})
}

// FlagBatch sets \Flagged, the star every mail client puts next to a message
// worth coming back to. Search can already filter on it, which is what makes
// it useful as a marker rather than just decoration.
func (c *IMAPClient) FlagBatch(ctx context.Context, folder string, uids []uint32) error {
	return c.storeFlags(ctx, folder, uids, imap.StoreFlagsAdd, imap.FlagFlagged)
}

// UnflagBatch clears \Flagged. Clearing it where it was never set is not an
// error, which is what IMAP does.
func (c *IMAPClient) UnflagBatch(ctx context.Context, folder string, uids []uint32) error {
	return c.storeFlags(ctx, folder, uids, imap.StoreFlagsDel, imap.FlagFlagged)
}

// AddKeyword sets an IMAP keyword such as $PendingApproval on messages.
func (c *IMAPClient) AddKeyword(ctx context.Context, folder string, uids []uint32, keyword string) error {
	return c.storeFlags(ctx, folder, uids, imap.StoreFlagsAdd, imap.Flag(keyword))
}

// RemoveKeyword clears an IMAP keyword. Clearing one that was never set is not
// an error, which is what IMAP does.
func (c *IMAPClient) RemoveKeyword(ctx context.Context, folder string, uids []uint32, keyword string) error {
	return c.storeFlags(ctx, folder, uids, imap.StoreFlagsDel, imap.Flag(keyword))
}

// FetchFlags reads the flags of one message without pulling its body, for
// deciding what to do with a message rather than reading it.
func (c *IMAPClient) FetchFlags(ctx context.Context, folder string, uid uint32) ([]string, error) {
	done, err := c.begin(ctx)
	if err != nil {
		return nil, err
	}
	defer done()

	if err := checkUIDs(uid); err != nil {
		return nil, err
	}
	if _, err := c.client.Select(folder, nil).Wait(); err != nil {
		return nil, fmt.Errorf("SELECT %s: %w", folder, err)
	}

	messages, err := c.client.Fetch(toUIDSet([]uint32{uid}), &imap.FetchOptions{
		Flags: true,
		UID:   true,
	}).Collect()
	if err != nil {
		return nil, fmt.Errorf("FETCH flags: %w", err)
	}
	if len(messages) == 0 {
		return nil, fmt.Errorf("message uid %d in %s: %w", uid, folder, ErrNotFound)
	}

	flags := make([]string, len(messages[0].Flags))
	for i, f := range messages[0].Flags {
		flags[i] = string(f)
	}
	return flags, nil
}

// MessageSize returns how many bytes the message is, as the server counts it
// (RFC822.SIZE): headers, body and attachments in their encoded form, which is
// what FetchRaw and FetchMessage would bring back. Nothing of the message is
// read to find out and it is not marked read, so this is the question to ask
// before fetching a message that may be too large to hold in memory.
//
// A UID that is not in the folder, and a folder that does not exist, are
// ErrNotFound.
func (c *IMAPClient) MessageSize(ctx context.Context, folder string, uid uint32) (int64, error) {
	done, err := c.begin(ctx)
	if err != nil {
		return 0, err
	}
	defer done()

	if err := checkUIDs(uid); err != nil {
		return 0, err
	}
	if _, err := c.client.Select(folder, nil).Wait(); err != nil {
		if isNoSuchMailbox(err) {
			return 0, fmt.Errorf("folder %q: %w", folder, ErrNotFound)
		}
		return 0, fmt.Errorf("SELECT %s: %w", folder, err)
	}

	messages, err := c.client.Fetch(toUIDSet([]uint32{uid}), &imap.FetchOptions{
		RFC822Size: true,
		UID:        true,
	}).Collect()
	if err != nil {
		return 0, fmt.Errorf("FETCH size: %w", err)
	}
	if len(messages) == 0 {
		return 0, fmt.Errorf("message uid %d in %s: %w", uid, folder, ErrNotFound)
	}
	return messages[0].RFC822Size, nil
}

func (c *IMAPClient) storeFlags(ctx context.Context, folder string, uids []uint32, op imap.StoreFlagsOp, flag imap.Flag) error {
	done, err := c.begin(ctx)
	if err != nil {
		return err
	}
	defer done()

	if err := checkUIDs(uids...); err != nil {
		return err
	}
	if _, err := c.client.Select(folder, nil).Wait(); err != nil {
		return fmt.Errorf("SELECT %s: %w", folder, err)
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("no flags in %s were changed: %w", folder, err)
	}
	storeFlags := &imap.StoreFlags{
		Op:     op,
		Flags:  []imap.Flag{flag},
		Silent: true,
	}
	if err := c.client.Store(toUIDSet(uids), storeFlags, nil).Close(); err != nil {
		return fmt.Errorf("STORE: %w", err)
	}
	return nil
}

// CheckUIDsExist returns which of the given UIDs actually exist in the folder.
func (c *IMAPClient) CheckUIDsExist(ctx context.Context, folder string, uids []uint32) ([]uint32, error) {
	done, err := c.begin(ctx)
	if err != nil {
		return nil, err
	}
	defer done()

	if err := checkUIDs(uids...); err != nil {
		return nil, err
	}
	if _, err := c.client.Select(folder, nil).Wait(); err != nil {
		if isNoSuchMailbox(err) {
			return nil, fmt.Errorf("folder %q: %w", folder, ErrNotFound)
		}
		return nil, fmt.Errorf("SELECT %s: %w", folder, err)
	}

	uidSet := toUIDSet(uids)
	fetchOpts := &imap.FetchOptions{UID: true}

	messages, err := c.client.Fetch(uidSet, fetchOpts).Collect()
	if err != nil {
		return nil, fmt.Errorf("FETCH UIDs: %w", err)
	}

	existing := make([]uint32, 0, len(messages))
	for _, msg := range messages {
		existing = append(existing, uint32(msg.UID))
	}
	return existing, nil
}

func (c *IMAPClient) CreateFolder(ctx context.Context, name string) error {
	done, err := c.begin(ctx)
	if err != nil {
		return err
	}
	defer done()

	c.logger.Debug("creating folder", "name", name)
	if err := c.client.Create(name, nil).Wait(); err != nil {
		return classifyFolderError("create", name, err)
	}
	return nil
}

func (c *IMAPClient) RenameFolder(ctx context.Context, oldName, newName string) error {
	done, err := c.begin(ctx)
	if err != nil {
		return err
	}
	defer done()

	c.logger.Debug("renaming folder", "old", oldName, "new", newName)
	if err := c.client.Rename(oldName, newName, nil).Wait(); err != nil {
		return classifyFolderError("rename", oldName, err)
	}
	return nil
}

func (c *IMAPClient) DeleteFolder(ctx context.Context, name string) error {
	done, err := c.begin(ctx)
	if err != nil {
		return err
	}
	defer done()

	c.logger.Debug("deleting folder", "name", name)
	if err := c.client.Delete(name).Wait(); err != nil {
		return classifyFolderError("delete", name, err)
	}
	return nil
}

func classifyFolderError(op, name string, err error) error {
	switch imapResponseCode(err) {
	case imap.ResponseCodeAlreadyExists:
		return fmt.Errorf("folder %q already exists: %w", name, ErrAlreadyExists)
	case imap.ResponseCodeNonExistent:
		return fmt.Errorf("folder %q does not exist: %w", name, ErrNotFound)
	}

	// Response codes are optional and plenty of servers answer with a bare NO,
	// so the wording is still worth a look before giving up.
	switch {
	case isNoSuchMailbox(err):
		return fmt.Errorf("folder %q does not exist: %w", name, ErrNotFound)
	case mentionsAlreadyExists(err):
		return fmt.Errorf("folder %q already exists: %w", name, ErrAlreadyExists)
	}
	return fmt.Errorf("folder %s %q: %w", op, name, err)
}

// imapResponseCode returns the code the server attached to a tagged NO or BAD,
// or the empty string if this is not a status response or carried no code.
func imapResponseCode(err error) imap.ResponseCode {
	var imapErr *imap.Error
	if errors.As(err, &imapErr) {
		return imapErr.Code
	}
	return ""
}

// isStatusResponse reports whether the server answered at all, as opposed to
// the exchange breaking underneath us.
func isStatusResponse(err error) bool {
	var imapErr *imap.Error
	return errors.As(err, &imapErr)
}

// AppendMessage stores a message in a folder and returns the UID the server
// gave it. A server without UIDPLUS does not say, and then the UID is 0 with
// a nil error: the message is saved, its UID is unknown. Zero is never a UID,
// and every call here that takes one refuses it with ErrInvalidUID, so the
// value cannot be passed on by accident.
//
// When the server refuses a message before taking it, the error carries the
// server's reason, and the underlying IMAP library then drops the connection:
// later calls on this client fail at once rather than hang, and a caller that
// wants to carry on has to connect again.
func (c *IMAPClient) AppendMessage(ctx context.Context, folder string, message []byte, flags []string) (uint32, error) {
	done, err := c.begin(ctx)
	if err != nil {
		return 0, err
	}
	defer done()

	c.logger.Debug("appending message", "folder", folder, "size", len(message))

	imapFlags := make([]imap.Flag, len(flags))
	for i, f := range flags {
		imapFlags[i] = imap.Flag(f)
	}

	appendOpts := &imap.AppendOptions{
		Flags: imapFlags,
	}

	appendCmd := c.client.Append(folder, int64(len(message)), appendOpts)

	// Close is called whatever Write did. It is what ends the command and
	// releases the connection's write lock; returning without it leaves
	// every later command, the logout in Close included, waiting on a lock
	// nobody will release. Write fails without sending anything when the
	// server turns the message down before asking for it, over size or
	// quota, and its error is then the server's answer.
	_, writeErr := appendCmd.Write(message)
	closeErr := appendCmd.Close()
	if writeErr != nil {
		return 0, fmt.Errorf("APPEND %s: %w", folder, writeErr)
	}
	if closeErr != nil {
		return 0, fmt.Errorf("APPEND %s: %w", folder, closeErr)
	}
	data, err := appendCmd.Wait()
	if err != nil {
		return 0, fmt.Errorf("APPEND %s: %w", folder, err)
	}
	if data != nil {
		return uint32(data.UID), nil
	}
	return 0, nil
}

// findByMessageID returns the highest UID in folder whose Message-ID header
// is id, or 0 when there is none. It is how a message that was just appended
// is found again on a server that did not report its UID.
func (c *IMAPClient) findByMessageID(ctx context.Context, folder, id string) (uint32, error) {
	done, err := c.begin(ctx)
	if err != nil {
		return 0, err
	}
	defer done()

	if _, err := c.client.Select(folder, nil).Wait(); err != nil {
		return 0, fmt.Errorf("SELECT %s: %w", folder, err)
	}
	data, err := c.client.UIDSearch(&imap.SearchCriteria{
		Header: []imap.SearchCriteriaHeaderField{{Key: "Message-Id", Value: id}},
	}, nil).Wait()
	if err != nil {
		return 0, fmt.Errorf("UID SEARCH Message-Id in %s: %w", folder, err)
	}
	var newest uint32
	for _, uid := range data.AllUIDs() {
		if uint32(uid) > newest {
			newest = uint32(uid)
		}
	}
	return newest, nil
}

func (c *IMAPClient) Search(ctx context.Context, folder string, criteria SearchCriteria) ([]Envelope, error) {
	page, err := c.SearchPage(ctx, folder, criteria)
	if err != nil {
		return nil, err
	}
	return page.Messages, nil
}

// SearchFoldersPage runs the same search over several folders and merges the
// results into one page, newest first by date, the order a single-folder
// search returns them in. Total counts every match across every folder,
// before the limit.
//
// Each result carries the folder it came from, which is not decoration: a UID
// only means something inside one mailbox, so a merged result cannot be acted
// on without it.
//
// The folders are searched in turn on the one connection, since IMAP has a
// single selected mailbox and there is nothing to run in parallel. The limit
// is applied twice, once per folder and once to the merge. Each folder gives
// its own newest, so the newest of those are the newest overall.
func (c *IMAPClient) SearchFoldersPage(ctx context.Context, folders []string, criteria SearchCriteria) (EnvelopePage, error) {
	if len(folders) == 1 {
		return c.SearchPage(ctx, folders[0], criteria)
	}

	page := EnvelopePage{Limit: criteria.Limit, Messages: []Envelope{}}
	var total int64

	for _, folder := range folders {
		if err := ctx.Err(); err != nil {
			return EnvelopePage{}, err
		}

		found, err := c.SearchPage(ctx, folder, criteria)
		if err != nil {
			return EnvelopePage{}, fmt.Errorf("searching %s: %w", folder, err)
		}
		total += int64(found.Total)
		page.Messages = append(page.Messages, found.Messages...)
	}
	page.Total = clampToUint32(total)

	// Date is the only ordering that means anything across mailboxes, UIDs
	// being unrelated between them. Folder and UID break ties so that two runs
	// of the same search agree.
	slices.SortStableFunc(page.Messages, func(a, b Envelope) int {
		if c := b.Date.Compare(a.Date); c != 0 {
			return c
		}
		if c := strings.Compare(a.Folder, b.Folder); c != 0 {
			return c
		}
		return cmp.Compare(b.UID, a.UID)
	})

	if criteria.Limit > 0 && len(page.Messages) > criteria.Limit {
		page.Messages = page.Messages[:criteria.Limit]
	}
	return page, nil
}

// SearchPage is Search plus how many messages matched before the limit cut the
// result down. A search that quietly returns its limit looks the same as one
// that found exactly that many.
//
// Results are newest first by date: the Date header, or for a message
// without a usable one, when the server received it. With a limit, they are
// the newest that many of everything that matched. UIDs do not decide either:
// a message that was imported or moved has a new UID and its old date, and
// cutting by UID first would drop newer mail in favour of it.
func (c *IMAPClient) SearchPage(ctx context.Context, folder string, criteria SearchCriteria) (EnvelopePage, error) {
	done, err := c.begin(ctx)
	if err != nil {
		return EnvelopePage{}, err
	}
	defer done()

	c.logger.Debug("searching", "folder", folder)

	if _, err := c.client.Select(folder, nil).Wait(); err != nil {
		if isNoSuchMailbox(err) {
			return EnvelopePage{}, fmt.Errorf("folder %q: %w", folder, ErrNotFound)
		}
		return EnvelopePage{}, fmt.Errorf("SELECT %s: %w", folder, err)
	}

	sc := buildIMAPSearchCriteria(criteria)
	data, err := c.client.UIDSearch(sc, nil).Wait()
	if err != nil {
		return EnvelopePage{}, fmt.Errorf("UID SEARCH: %w", err)
	}

	allUIDs := data.AllUIDs()
	page := EnvelopePage{
		Total:    clampToUint32(int64(len(allUIDs))),
		Limit:    criteria.Limit,
		Messages: []Envelope{},
	}

	if len(allUIDs) == 0 {
		return page, nil
	}

	// More matches than were asked for: find out which are the newest
	// before fetching anything about them. Only their dates are read here.
	if criteria.Limit > 0 && len(allUIDs) > criteria.Limit {
		if allUIDs, err = c.newestByDate(ctx, allUIDs, criteria.Limit); err != nil {
			return EnvelopePage{}, err
		}
	}

	fetchOpts := &imap.FetchOptions{
		Envelope:     true,
		Flags:        true,
		UID:          true,
		RFC822Size:   true,
		InternalDate: true,
	}

	messages, err := c.client.Fetch(imap.UIDSetNum(allUIDs...), fetchOpts).Collect()
	if err != nil {
		return EnvelopePage{}, fmt.Errorf("FETCH search results: %w", err)
	}

	dated := make([]datedUID, 0, len(messages))
	byUID := make(map[imap.UID]Envelope, len(messages))
	for _, msg := range messages {
		env := imapEnvelopeToEnvelope(msg, folder)
		byUID[msg.UID] = env
		dated = append(dated, datedUID{uid: msg.UID, date: dateOrArrival(env.Date, msg.InternalDate)})
	}
	sortNewestFirst(dated)

	envelopes := make([]Envelope, 0, len(dated))
	for _, d := range dated {
		envelopes = append(envelopes, byUID[d.uid])
	}
	page.Messages = envelopes
	return page, nil
}

// datedUID is a message and the date it is ordered by.
type datedUID struct {
	uid  imap.UID
	date time.Time
}

// sortNewestFirst orders by date, newest first. Among messages of one date
// the one that arrived later, which is the higher UID, comes first.
func sortNewestFirst(dated []datedUID) {
	slices.SortFunc(dated, func(a, b datedUID) int {
		if c := b.date.Compare(a.date); c != 0 {
			return c
		}
		return cmp.Compare(b.uid, a.uid)
	})
}

// dateOrArrival is the date a message is ordered by: what its Date header
// says, or when that is missing or unreadable, when the server received it.
// It is the rule the SORT extension (RFC 5256) uses for the same purpose.
func dateOrArrival(date, arrival time.Time) time.Time {
	if date.IsZero() {
		return arrival
	}
	return date
}

// searchDateBatch is how many messages' dates are asked for in one FETCH.
const searchDateBatch = 1000

// newestByDate returns the limit newest of uids, by dateOrArrival. It reads
// the Date header and the arrival time of every one of them and nothing
// else, which is the least that settles the order: the alternative, cutting
// the list by UID first, is cheaper and wrong.
func (c *IMAPClient) newestByDate(ctx context.Context, uids []imap.UID, limit int) ([]imap.UID, error) {
	dated := make([]datedUID, 0, len(uids))

	for start := 0; start < len(uids); start += searchDateBatch {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		batch := uids[start:min(start+searchDateBatch, len(uids))]

		messages, err := c.client.Fetch(imap.UIDSetNum(batch...), &imap.FetchOptions{
			UID:          true,
			InternalDate: true,
			BodySection: []*imap.FetchItemBodySection{{
				Specifier:    imap.PartSpecifierHeader,
				HeaderFields: []string{"Date"},
				Peek:         true,
			}},
		}).Collect()
		if err != nil {
			return nil, fmt.Errorf("FETCH dates of search results: %w", err)
		}
		for _, msg := range messages {
			var date time.Time
			for _, section := range msg.BodySection {
				date = dateFrom(section.Bytes)
				break
			}
			dated = append(dated, datedUID{uid: msg.UID, date: dateOrArrival(date, msg.InternalDate)})
		}
	}

	sortNewestFirst(dated)
	if len(dated) > limit {
		dated = dated[:limit]
	}
	newest := make([]imap.UID, len(dated))
	for i, d := range dated {
		newest[i] = d.uid
	}
	return newest, nil
}

// FetchThread returns the conversation the message at uid in folders[0]
// belongs to, oldest first, looking in every folder named.
//
// It is FetchThreadWithOptions with the default limits, for a caller that
// wants the messages and nothing else. What that call reports as missing (a
// folder that could not be searched, a limit that was reached) is logged
// here and otherwise lost, so a caller that acts on "nobody replied" should
// use FetchThreadWithOptions and read the warnings.
func (c *IMAPClient) FetchThread(ctx context.Context, folders []string, uid uint32) ([]Message, error) {
	thread, err := c.FetchThreadWithOptions(ctx, folders, uid, ThreadOptions{})
	if err != nil {
		return nil, err
	}
	for _, w := range thread.Warnings {
		c.logger.Warn("thread may be incomplete", "reason", w)
	}
	return thread.Messages, nil
}

// FetchThreadWithOptions returns the conversation the message at uid in
// folders[0] belongs to, oldest first, with what is known to be missing from
// it. With no folders named it looks in INBOX and in the account's Sent
// folder, found the way FindSpecialFolder finds it.
//
// Members are found by following identifiers: what the message calls itself
// and what it names in In-Reply-To and References, then the same for every
// message those turn up, across all the folders. The work is bounded by
// opts, and whatever a bound or a failure kept out is said in Warnings. A
// thread with no warnings is everything that could be found.
//
// An interrupted walk is an error, not a short thread.
func (c *IMAPClient) FetchThreadWithOptions(ctx context.Context, folders []string, uid uint32, opts ThreadOptions) (Thread, error) {
	c.logger.Debug("fetching thread", "folders", folders, "uid", uid)

	// A folder the caller named and that cannot be searched is worth a
	// warning. One of the defaults that this account does not have is not.
	named := len(folders) > 0
	var sentErr error
	if !named {
		// The inbox, and the Sent folder under whatever name this account
		// has it: the configured one, the one the server marks, or a
		// conventional one. A literal "Sent" finds half the conversation
		// only on the accounts that happen to call it that.
		sent, err := c.specialFolderOr(ctx, "\\Sent", "Sent")
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return Thread{}, ctxErr
			}
			sent, sentErr = "Sent", err
		}
		folders = []string{"INBOX", sent}
	}

	target, err := c.FetchMessage(ctx, folders[0], uid, true)
	if err != nil {
		return Thread{}, fmt.Errorf("fetching target message: %w", err)
	}

	walk := &threadWalk{
		client:  c,
		opts:    opts.withDefaults(),
		named:   named,
		found:   map[string]threadMember{},
		skipped: map[string]bool{},
	}
	if sentErr != nil {
		walk.warn("the Sent folder could not be looked up, so %q was tried: %v", folders[1], sentErr)
	}
	if opts.DropAttachmentData {
		dropAttachmentData(target)
	}

	// The identifiers to search for first: what the target calls itself, and
	// what it names as an ancestor. A message that carries none is a thread
	// of one, there being nothing to match anything else against.
	frontier := dedupeIDs(walk.identifiers(target.MessageID, []string{target.InReplyTo}, target.References), nil)
	if len(frontier) == 0 {
		return Thread{Messages: []Message{*target}, Warnings: walk.warnings}, nil
	}
	if target.MessageID != "" {
		walk.add(target.MessageID, threadMember{folder: folders[0], uid: uid, size: int64(target.Size)})
	}

	// Each round searches for what the previous one turned up. A thread whose
	// members all carry the full ancestry is exhausted in one, but clients
	// that truncate References leave members reachable only through their
	// neighbours, and a single hop used to lose them.
	searched := map[string]bool{}
	for round := 0; len(frontier) > 0 && !walk.stopped; round++ {
		if round == maxThreadRounds {
			walk.warn("the search for more messages stopped after %d rounds; there may be more", maxThreadRounds)
			break
		}
		for _, id := range frontier {
			searched[id] = true
		}
		next, err := walk.expand(ctx, folders, frontier)
		if err != nil {
			return Thread{}, err
		}
		frontier = dedupeIDs(next, searched)
	}

	messages, err := walk.fetchBodies(ctx, target)
	if err != nil {
		return Thread{}, err
	}
	return Thread{Messages: messages, Warnings: walk.warnings}, nil
}

// threadWalk is one FetchThreadWithOptions in progress: what it has found,
// what it has spent, and what it has to say about what it could not do.
type threadWalk struct {
	client *IMAPClient
	opts   ThreadOptions
	named  bool

	// found is where each member lives, by Message-ID; order is the order
	// they were found in, which map iteration would not keep.
	found map[string]threadMember
	order []string

	searches int
	// stopped means a limit was reached and no more is to be looked for.
	stopped bool
	// skipped names the folders that are no longer searched, having failed.
	skipped map[string]bool

	warnings []string
}

// warn records something that keeps the thread from being complete, once.
func (w *threadWalk) warn(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	if slices.Contains(w.warnings, msg) {
		return
	}
	w.warnings = append(w.warnings, msg)
	w.client.logger.Debug("thread incomplete", "reason", msg)
}

func (w *threadWalk) add(id string, at threadMember) {
	w.found[id] = at
	w.order = append(w.order, id)
}

// identifiers lists what to search for on account of one message, nearest
// first: its own identifier, what it answers, and the ancestors it names.
//
// A References header is as long as its sender cares to make it, and every
// identifier costs three searches in every folder. So only so many are
// followed: the oldest, which lead to the root, and the newest, which lead to
// the neighbours. Real threads fit; when one does not, the thread says so.
func (w *threadWalk) identifiers(messageID string, inReplyTo, references []string) []string {
	if len(references) > maxThreadRefs {
		w.warn("a message in this thread refers to %d earlier messages; only the first %d and the last %d of them were looked for",
			len(references), threadRefsHead, maxThreadRefs-threadRefsHead)
		kept := make([]string, 0, maxThreadRefs)
		kept = append(kept, references[:threadRefsHead]...)
		kept = append(kept, references[len(references)-(maxThreadRefs-threadRefsHead):]...)
		references = kept
	}
	ids := make([]string, 0, len(references)+len(inReplyTo)+1)
	ids = append(ids, messageID)
	ids = append(ids, inReplyTo...)
	return append(ids, references...)
}

// full reports whether the thread already holds as many messages as it may,
// and stops the walk if so. It is asked when one more member has turned up,
// so the warning is a fact: a thread of exactly the limit is complete, and
// is not said to be cut short.
func (w *threadWalk) full() bool {
	if len(w.found) < w.opts.MaxMessages {
		return false
	}
	w.stopped = true
	w.warn("the thread has more than %d messages; only the first %d found are included", w.opts.MaxMessages, w.opts.MaxMessages)
	return true
}

// expand searches every folder for the identifiers in frontier, records
// where each match lives, and returns the identifiers those matches bring in.
// The only error is the context's.
//
// Discovery never fetches a body. What it needs is the envelope, which the
// server has already parsed, and the References header, which the envelope
// does not carry. The version before this fetched every hit in full,
// attachments included, and did it once per search that matched.
func (w *threadWalk) expand(ctx context.Context, folders, frontier []string) ([]string, error) {
	var next []string

	for _, folder := range folders {
		if w.skipped[folder] {
			continue
		}
		found, err := w.expandFolder(ctx, folder, frontier)
		if err != nil {
			return nil, err
		}
		next = append(next, found...)
		if w.stopped {
			break
		}
	}
	return next, nil
}

// expandFolder is expand for one folder. It is one operation on the
// connection: the folder stays the selected one for all of its searches.
func (w *threadWalk) expandFolder(ctx context.Context, folder string, frontier []string) ([]string, error) {
	c := w.client
	done, err := c.begin(ctx)
	if err != nil {
		return nil, err
	}
	defer done()

	if _, err := c.client.Select(folder, nil).Wait(); err != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		w.skipped[folder] = true
		if w.named || !isNoSuchMailbox(err) {
			w.warn("folder %q could not be searched: %v", folder, err)
		}
		return nil, nil
	}

	var next []string
	for _, id := range frontier {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if w.searches+threadSearchesPerID > w.opts.MaxSearches {
			w.stopped = true
			w.warn("the search for more messages stopped after %d searches; there may be more", w.opts.MaxSearches)
			return next, nil
		}

		candidates, err := c.searchThreadHeaders(folder, id, &w.searches)
		if err != nil {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			// One failure is enough to know the folder's answers cannot be
			// relied on; asking again for every identifier would only say
			// so that many times.
			w.skipped[folder] = true
			w.warn("folder %q could not be searched: %v", folder, err)
			return next, nil
		}

		for _, cand := range candidates {
			// Without an identifier there is nothing to key the message by
			// and nothing to expand from, so it cannot take part.
			if cand.messageID == "" {
				continue
			}
			if _, already := w.found[cand.messageID]; already {
				continue
			}
			if w.full() {
				return next, nil
			}

			w.add(cand.messageID, threadMember{folder: folder, uid: cand.uid, size: cand.size})
			next = append(next, w.identifiers(cand.messageID, nil, cand.references)...)
		}
	}
	return next, nil
}

// searchThreadHeaders finds messages in the selected folder that name id in
// any of the three headers that tie a thread together, and reads back only
// enough of each to carry on.
//
// What the server returns is a list of candidates, not of members. HEADER
// search matches substrings, so a search for "a@example.org" also finds
// "ba@example.org" and anything that refers to it. A candidate is kept only
// when one of its own identifiers is id, exactly.
func (c *IMAPClient) searchThreadHeaders(folder, id string, searches *int) ([]threadCandidate, error) {
	// Three searches rather than one with a nested OR. A SEARCH that returns
	// identifiers is cheap and the FETCH that follows is not, so the union is
	// what matters, and it is fetched once. Nesting OR is legal but not worth
	// depending on when the saving is a round trip.
	var uids []imap.UID
	seen := map[imap.UID]bool{}

	for _, header := range []string{"Message-Id", "References", "In-Reply-To"} {
		*searches++
		data, err := c.client.UIDSearch(&imap.SearchCriteria{
			Header: []imap.SearchCriteriaHeaderField{{Key: header, Value: id}},
		}, nil).Wait()
		if err != nil {
			return nil, fmt.Errorf("UID SEARCH %s in %s: %w", header, folder, err)
		}
		for _, u := range data.AllUIDs() {
			if !seen[u] {
				seen[u] = true
				uids = append(uids, u)
			}
		}
	}

	if len(uids) == 0 {
		return nil, nil
	}

	messages, err := c.client.Fetch(imap.UIDSetNum(uids...), &imap.FetchOptions{
		UID:        true,
		Envelope:   true,
		RFC822Size: true,
		BodySection: []*imap.FetchItemBodySection{{
			Specifier:    imap.PartSpecifierHeader,
			HeaderFields: []string{"References"},
			Peek:         true,
		}},
	}).Collect()
	if err != nil {
		return nil, fmt.Errorf("FETCH thread headers in %s: %w", folder, err)
	}

	candidates := make([]threadCandidate, 0, len(messages))
	for _, msg := range messages {
		cand := threadCandidate{uid: uint32(msg.UID), size: msg.RFC822Size}
		if msg.Envelope != nil {
			cand.messageID = msg.Envelope.MessageID
			cand.references = append(cand.references, msg.Envelope.InReplyTo...)
		}
		for _, section := range msg.BodySection {
			cand.references = append(cand.references, referencesFrom(section.Bytes)...)
			break
		}
		if !cand.names(id) {
			continue
		}
		candidates = append(candidates, cand)
	}
	return candidates, nil
}

// names reports whether the candidate is the message called id, or says that
// id came before it.
func (cand threadCandidate) names(id string) bool {
	id = bareMessageID(id)
	if id == "" {
		return false
	}
	if bareMessageID(cand.messageID) == id {
		return true
	}
	return slices.ContainsFunc(cand.references, func(ref string) bool {
		return bareMessageID(ref) == id
	})
}

// bareMessageID is an identifier without the angle brackets and space it is
// written with in a header, so that two spellings of one identifier compare
// equal. Nothing else is folded: the part before the @ is case-sensitive.
func bareMessageID(id string) string {
	id = strings.TrimSpace(id)
	id = strings.TrimPrefix(id, "<")
	id = strings.TrimSuffix(id, ">")
	return strings.TrimSpace(id)
}

// fetchBodies pulls the full message for each member discovery located,
// oldest first. The target is already in hand and is not fetched twice. The
// only error is the context's; a member that cannot be read is a warning.
func (w *threadWalk) fetchBodies(ctx context.Context, target *Message) ([]Message, error) {
	messages := make([]Message, 0, len(w.found)+1)
	messages = append(messages, *target)

	// Sizes are the server's count of each message's bytes, known from
	// discovery, so a message that would take the thread past its allowance
	// is left on the server and not fetched to find out.
	used := int64(target.Size)
	leftOut := 0

	for _, id := range w.order {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if id == target.MessageID {
			continue
		}
		at := w.found[id]
		if used+at.size > w.opts.MaxBytes {
			leftOut++
			continue
		}

		msg, err := w.client.FetchMessage(ctx, at.folder, at.uid, true)
		if err != nil {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			w.warn("message %d in %s is part of the thread but could not be read: %v", at.uid, at.folder, err)
			continue
		}
		used += at.size
		if w.opts.DropAttachmentData {
			dropAttachmentData(msg)
		}
		messages = append(messages, *msg)
	}
	if leftOut > 0 {
		w.warn("%d message(s) were left out: the thread holds more than the %d bytes allowed", leftOut, w.opts.MaxBytes)
	}

	// Identifier breaks the tie so that two runs of the same command agree.
	slices.SortFunc(messages, func(a, b Message) int {
		if c := a.Date.Compare(b.Date); c != 0 {
			return c
		}
		return strings.Compare(a.MessageID, b.MessageID)
	})
	return messages, nil
}

// dropAttachmentData lets go of a message's attachment bytes, keeping what
// describes them: name, type and size.
func dropAttachmentData(msg *Message) {
	for i := range msg.Attachments {
		msg.Attachments[i].Data = nil
	}
}

// dedupeIDs returns the non-empty identifiers in ids, each once, leaving out
// any that excluded already covers.
func dedupeIDs(ids []string, excluded map[string]bool) []string {
	out := make([]string, 0, len(ids))
	seen := make(map[string]bool, len(ids))

	for _, id := range ids {
		if id == "" || seen[id] || excluded[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}

// SelectableFolders names every folder that can actually hold messages. It is
// ListFolders minus the ones a server reports \Noselect, which are containers
// for other folders and cannot be selected, let alone searched.
//
// Nothing else is filtered. A server that presents a virtual folder holding
// copies of everything, as Gmail's All Mail does, will have it listed here and
// a search across all folders will find each message twice: once where it
// lives and once there. Leaving it out would make "all folders" untrue in a
// way the caller could not see.
func (c *IMAPClient) SelectableFolders(ctx context.Context) ([]string, error) {
	folders, err := c.ListFolders(ctx)
	if err != nil {
		return nil, err
	}

	names := make([]string, 0, len(folders))
	for _, f := range folders {
		if slices.ContainsFunc(f.Attributes, func(a string) bool {
			return strings.EqualFold(a, "\\Noselect")
		}) {
			continue
		}
		names = append(names, f.Name)
	}
	return names, nil
}

func (c *IMAPClient) FindSpecialFolder(ctx context.Context, attr string) (string, error) {
	// An explicit override wins outright, including over what the server
	// advertises. It exists precisely for accounts where that is wrong, so
	// second-guessing it would defeat the point. Whether the folder exists is
	// left to the caller, which either creates it or fails naming it.
	if name := c.config.SpecialFolderOverride(attr); name != "" {
		return name, nil
	}

	folders, err := c.ListFolders(ctx)
	if err != nil {
		return "", err
	}
	if name, ok := matchSpecialFolder(folders, attr, ""); ok {
		return name, nil
	}
	// Not marked by the server, and not under a conventional name at the
	// top level or under the inbox. One more place: a server that keeps
	// personal folders under some other prefix says so in NAMESPACE.
	if prefix := c.personalPrefix(ctx, folders); prefix != "" {
		if name, ok := matchSpecialFolder(folders, attr, prefix); ok {
			return name, nil
		}
	}
	return "", fmt.Errorf("special folder %s: %w", attr, ErrNotFound)
}

// personalPrefix is what this server puts in front of the names of a
// person's own folders: nothing on most, "INBOX." or "INBOX/" on those that
// keep every folder under the inbox. A folder created without it is refused
// there, or ends up where no mail client shows it.
//
// The server is asked (NAMESPACE, RFC 2342). One that cannot be asked is
// judged by its listing: when it has folders and every one of them is under
// the inbox, that is where folders go.
func (c *IMAPClient) personalPrefix(ctx context.Context, folders []Folder) string {
	if prefix, ok := c.askNamespace(ctx); ok {
		return prefix
	}
	return prefixFromListing(folders)
}

// askNamespace returns the prefix of the personal namespace, and whether the
// server gave one. The answer does not change within a connection, so it is
// asked for once.
func (c *IMAPClient) askNamespace(ctx context.Context) (string, bool) {
	done, err := c.begin(ctx)
	if err != nil {
		return "", false
	}
	defer done()

	if c.namespaceKnown {
		return c.namespace, true
	}
	if !c.client.Caps().Has(imap.CapNamespace) {
		return "", false
	}
	data, err := c.client.Namespace().Wait()
	if err != nil || len(data.Personal) == 0 {
		return "", false
	}
	c.namespace, c.namespaceKnown = data.Personal[0].Prefix, true
	return c.namespace, true
}

// prefixFromListing reads the personal prefix off a folder listing: the
// inbox and its delimiter, when the server has other folders and all of them
// are under the inbox. Anything else, an empty account included, says
// nothing, and nothing is the answer.
func prefixFromListing(folders []Folder) string {
	prefix := ""
	for _, f := range folders {
		if strings.EqualFold(f.Name, "INBOX") {
			continue
		}
		under, ok := underInbox(f)
		if !ok {
			return ""
		}
		prefix = f.Name[:len(f.Name)-len(under)]
	}
	return prefix
}

// underInbox returns what follows the inbox and the delimiter in a folder's
// name, for a folder that is inside the inbox: "Sent" for "INBOX.Sent".
func underInbox(f Folder) (rest string, ok bool) {
	head := "INBOX" + f.Delimiter
	if f.Delimiter == "" || len(f.Name) <= len(head) || !strings.EqualFold(f.Name[:len(head)], head) {
		return "", false
	}
	return f.Name[len(head):], true
}

// placeFolder returns the name under which a new folder called name should
// be created on this server.
func (c *IMAPClient) placeFolder(ctx context.Context, name string) (string, error) {
	folders, err := c.ListFolders(ctx)
	if err != nil {
		return "", err
	}
	return c.personalPrefix(ctx, folders) + name, nil
}

// DraftsFolder names the folder drafts are kept in: the configured override,
// else the folder the server marks as \Drafts or lists under a conventional
// name, else "Drafts" for a server that has none yet, with the prefix in
// front that such a server keeps personal folders under ("INBOX.Drafts").
//
// Only a server that answered and named no drafts folder gets the
// conventional name. A LIST that failed is returned as the error it is: on
// an account whose drafts are in "Utkast" or "Entwürfe", "Drafts" may be an
// unrelated folder holding other messages under the same UIDs.
//
// Look it up once and use that name for everything done to one draft, so
// that what was listed or checked and what is then sent or removed are in
// the same folder. SendDraftOptions.Folder takes it.
func (c *IMAPClient) DraftsFolder(ctx context.Context) (string, error) {
	return c.specialFolderOr(ctx, "\\Drafts", "Drafts")
}

// specialFolderOr is FindSpecialFolder with a name to use when the server has
// no such folder. Any other failure to find out is passed on.
func (c *IMAPClient) specialFolderOr(ctx context.Context, attr, fallback string) (string, error) {
	folder, err := c.FindSpecialFolder(ctx, attr)
	if errors.Is(err, ErrNotFound) {
		if folder, err = c.placeFolder(ctx, fallback); err != nil {
			return "", fmt.Errorf("finding where the %s folder goes: %w", attr, err)
		}
		return folder, nil
	}
	if err != nil {
		return "", fmt.Errorf("finding the %s folder: %w", attr, err)
	}
	return folder, nil
}

// specialFolderFallbacks lists conventional names to try when the server does
// not advertise the attribute, in preference order.
var specialFolderFallbacks = map[string][]string{
	"\\Archive": {"Archive", "Archives"},
	"\\Sent":    {"Sent", "Sent Messages", "Sent Items"},
	"\\Drafts":  {"Drafts", "Draft"},
	"\\Trash":   {"Trash", "Deleted Items", "Deleted Messages"},
	"\\Junk":    {"Junk", "Spam", "Junk E-mail", "Junk Mail"},
}

// matchSpecialFolder resolves a special-use attribute to a folder name. What
// the server advertises always wins, because the conventional English names
// are wrong on any localized account.
//
// Failing that, the conventional names are looked for, in order of
// preference, and each of them in three places: at the top level, directly
// under the inbox ("INBOX.Trash"), which is where a whole family of servers
// keeps every folder, and directly under prefix when there is one. Nowhere
// deeper: "Projects/Archive" is a folder of somebody's own.
func matchSpecialFolder(folders []Folder, attr, prefix string) (string, bool) {
	for _, f := range folders {
		for _, a := range f.Attributes {
			if strings.EqualFold(a, attr) {
				return f.Name, true
			}
		}
	}

	for _, name := range specialFolderFallbacks[attr] {
		for _, f := range folders {
			if strings.EqualFold(f.Name, name) {
				return f.Name, true
			}
		}
		for _, f := range folders {
			if rest, ok := underInbox(f); ok && strings.EqualFold(rest, name) {
				return f.Name, true
			}
		}
		if prefix == "" {
			continue
		}
		for _, f := range folders {
			if strings.EqualFold(f.Name, prefix+name) {
				return f.Name, true
			}
		}
	}
	return "", false
}

// --- helpers ---

// checkUIDs refuses a UID that cannot name a message. UIDs start at 1, and
// the wire form of 0 in a UID set is "*", which the server reads as the
// newest message in the folder. Every call that takes UIDs runs this before
// it sends anything, so a zero that slipped through a caller (an unset
// variable, an APPEND that returned no UID) fails instead of acting on
// somebody's latest mail.
func checkUIDs(uids ...uint32) error {
	for _, uid := range uids {
		if uid == 0 {
			return fmt.Errorf("UID 0 does not name a message: %w", ErrInvalidUID)
		}
	}
	return nil
}

func toUIDSet(uids []uint32) imap.UIDSet {
	imapUIDs := make([]imap.UID, len(uids))
	for i, u := range uids {
		imapUIDs[i] = imap.UID(u)
	}
	return imap.UIDSetNum(imapUIDs...)
}

// envelopeAddresses converts an address list from an IMAP envelope, leaving
// out the markers IMAP uses for RFC 5322 group syntax. A group such as
// "undisclosed-recipients:;" arrives as an entry opening it and one closing
// it, neither of which has a host or is an address; the members in between,
// if any, are ordinary entries and are kept.
func envelopeAddresses(list []imap.Address) []Address {
	var out []Address
	for i := range list {
		addr := list[i].Addr()
		if addr == "" {
			continue
		}
		out = append(out, Address{Name: list[i].Name, Address: addr})
	}
	return out
}

func imapEnvelopeToEnvelope(msg *imapclient.FetchMessageBuffer, folder string) Envelope {
	env := msg.Envelope

	var from Address
	var to, cc []Address
	if env != nil {
		if senders := envelopeAddresses(env.From); len(senders) > 0 {
			from = senders[0]
		}
		to = envelopeAddresses(env.To)
		cc = envelopeAddresses(env.Cc)
	}

	flags := make([]string, len(msg.Flags))
	for i, f := range msg.Flags {
		flags[i] = string(f)
	}

	subject := ""
	var date time.Time
	if env != nil {
		subject = env.Subject
		date = env.Date
	}

	return Envelope{
		UID:     uint32(msg.UID),
		Folder:  folder,
		Subject: subject,
		From:    from,
		To:      to,
		Cc:      cc,
		Date:    date,
		Flags:   flags,
		Size:    clampToUint32(msg.RFC822Size),
	}
}

func buildIMAPSearchCriteria(criteria SearchCriteria) *imap.SearchCriteria {
	sc := &imap.SearchCriteria{}

	if criteria.From != "" {
		sc.Header = append(sc.Header, imap.SearchCriteriaHeaderField{Key: "From", Value: criteria.From})
	}
	if criteria.To != "" {
		sc.Header = append(sc.Header, imap.SearchCriteriaHeaderField{Key: "To", Value: criteria.To})
	}
	if criteria.Subject != "" {
		sc.Header = append(sc.Header, imap.SearchCriteriaHeaderField{Key: "Subject", Value: criteria.Subject})
	}
	if criteria.Body != "" {
		sc.Body = []string{criteria.Body}
	}
	if criteria.Since != nil {
		sc.Since = *criteria.Since
	}
	if criteria.Before != nil {
		sc.Before = *criteria.Before
	}
	if criteria.Unseen {
		sc.NotFlag = append(sc.NotFlag, imap.FlagSeen)
	}
	if criteria.Flagged {
		sc.Flag = append(sc.Flag, imap.FlagFlagged)
	}
	for _, kw := range criteria.Keywords {
		sc.Flag = append(sc.Flag, imap.Flag(kw))
	}

	return sc
}

const (
	// maxThreadRounds bounds the reference expansion. It is a backstop rather
	// than the real limit: an identifier is only ever searched for once, so
	// the walk runs out of new ones and stops on its own. What it costs is
	// round trips, and a thread whose members carry the full ancestry, which
	// is what the standard asks for, is done in one round however high this
	// is. The rounds are spent on chains left by clients that truncate
	// References, where each message reaches only its neighbour and the walk
	// advances one hop in each direction per round.
	maxThreadRounds = 16

	// maxThreadRefs is how many of the identifiers one message names are
	// followed, and threadRefsHead how many of those come from the start of
	// its References, where the root of the thread is. The rest come from
	// the end, where its neighbours are.
	maxThreadRefs  = 50
	threadRefsHead = 10

	// threadSearchesPerID is what looking for one identifier in one folder
	// costs: a search of each header that can name it.
	threadSearchesPerID = 3
)

// threadMember is where a message was found, before its body is fetched, and
// how large the server says it is.
type threadMember struct {
	folder string
	uid    uint32
	size   int64
}

// threadCandidate is what discovery learns about a message without reading it:
// what it calls itself, what it says came before, and its size.
type threadCandidate struct {
	uid        uint32
	size       int64
	messageID  string
	references []string
}

// clampToUint32 narrows a count or size the protocol hands over as a wider
// type. Nothing an IMAP server legitimately reports comes near the ceiling, so
// a value that does is a broken server or our own bug; saturating says the
// number was too large, where wrapping would produce a small one that looks
// entirely plausible. A negative, which only a broken server sends, reads as
// zero rather than as four billion.
func clampToUint32(n int64) uint32 {
	switch {
	case n < 0:
		return 0
	case n > math.MaxUint32:
		return math.MaxUint32
	default:
		return uint32(n)
	}
}

// isNoSuchMailbox reports whether the server said the mailbox is missing. The
// NONEXISTENT response code is the reliable signal; the wording below is the
// fallback for the many servers that do not send one.
func isNoSuchMailbox(err error) bool {
	if imapResponseCode(err) == imap.ResponseCodeNonExistent {
		return true
	}
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "no such mailbox") ||
		strings.Contains(s, "doesn't exist") ||
		strings.Contains(s, "not found") ||
		strings.Contains(s, "nonexistent")
}

// mentionsAlreadyExists is the wording fallback for ALREADYEXISTS.
func mentionsAlreadyExists(err error) bool {
	return strings.Contains(strings.ToLower(err.Error()), "already exists")
}

// sameFolder reports whether two names are the same mailbox. Mailbox names
// are case-sensitive, with the one exception the protocol makes: INBOX in any
// case is the inbox.
func sameFolder(a, b string) bool {
	if strings.EqualFold(a, "INBOX") && strings.EqualFold(b, "INBOX") {
		return true
	}
	return a == b
}
