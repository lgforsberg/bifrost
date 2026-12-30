# mail

Go library for IMAP, SMTP, and MIME operations — the engine behind the Bifrost CLI.

**Import:** `github.com/lgforsberg/bifrost/mail`
**Package:** `mail`

## Dependencies

| Dependency | Purpose |
|-----------|---------|
| `go-imap/v2` | IMAP client protocol |
| `go-message` | MIME parsing and generation |
| `go-smtp` | SMTP delivery |
| `go-sasl` | SASL authentication (PLAIN, LOGIN) |
| `google/uuid` | Message-ID generation |

---

## Data Types

### Address

Email address with optional display name.

```go
type Address struct {
    Name    string `json:"name"`
    Address string `json:"address"`
}

func (a Address) String() string  // "Name <addr>" or just "addr"
```

### AccountConfig

IMAP/SMTP connection credentials.

```go
type AccountConfig struct {
    Address        string
    DisplayName    string
    IMAPHost       string
    IMAPPort       int    // default 993
    IMAPEncryption string // "tls", "starttls", "none"
    SMTPHost       string
    SMTPPort       int    // default 587
    SMTPEncryption string // "starttls", "tls", "none"
    Username       string // defaults to Address if empty
    Password       string
    AuthMechanism  string      // "" for a password, or AuthXOAuth2 / AuthOAuthBearer
    TokenSource    TokenSource // required when AuthMechanism is a token mechanism
    Timeout        time.Duration // 0 leaves the built-in network timeouts
}

func (a *AccountConfig) EffectiveUsername() string
```

### Authentication

```go
const (
    AuthPassword    = ""            // IMAP LOGIN, SMTP AUTH PLAIN
    AuthXOAuth2     = "xoauth2"     // Google's mechanism, and the one Microsoft 365 requires
    AuthOAuthBearer = "oauthbearer" // RFC 7628
)

type TokenSource func(ctx context.Context) (string, error)
```

Set `AuthMechanism` and `TokenSource` together to authenticate with an OAuth2 access token, which Gmail and Microsoft 365 now require. Prefer `AuthXOAuth2`: Microsoft accepts only that one, and Gmail accepts it too.

Acquiring the token is not this package's business. `TokenSource` is called once per connection, so it can return a cached token and refresh when that expires, and the token is never stored on the config. The CLI implements one that runs a command from the account's configuration; a library caller can do whatever suits it.

A refusal is reported as `ErrAuthFailed`, distinguished from a server that does not offer the mechanism at all, which says so and lists what it does offer. Where XOAUTH2 returns a reason (usually a missing scope), it is included in the error.

### Envelope

Lightweight message metadata from IMAP FETCH (no body content).

```go
type Envelope struct {
    UID     uint32    `json:"uid"`
    Folder  string    `json:"folder,omitempty"`
    Subject string    `json:"subject"`
    From    Address   `json:"from"`
    To      []Address `json:"to"`
    Cc      []Address `json:"cc,omitempty"`
    Date    time.Time `json:"date"`
    Flags   []string  `json:"flags"`
    Size    uint32    `json:"size"`
}
```

### Message

Full message content. Embeds Envelope (promotes UID, Subject, From, etc.).

```go
type Message struct {
    Envelope
    TextBody    string       `json:"textBody"`
    HTMLBody    string       `json:"htmlBody,omitempty"`
    Attachments []Attachment `json:"attachments,omitempty"`
    MessageID   string       `json:"messageId"`
    InReplyTo   string       `json:"inReplyTo,omitempty"`
    References  []string     `json:"references,omitempty"`
    Folder      string       `json:"folder,omitempty"`
}
```

`Folder` is the mailbox the message was fetched from, the same as `Envelope.Folder`. A UID names a message only inside one mailbox, so keep the two together.

### Folder

IMAP folder metadata.

```go
type Folder struct {
    Name       string   `json:"name"`
    Delimiter  string   `json:"delimiter"`
    Attributes []string `json:"attributes,omitempty"`
}
```

### Attachment

Every part of a message that is not its text: files, pictures shown in the text, invitations. `Data` is nil when fetched with `--no-attachments` or listed via envelope.

```go
type Attachment struct {
    Filename    string `json:"filename"`
    ContentType string `json:"contentType"`
    Size        int64  `json:"size"`
    Data        []byte `json:"data,omitempty"`
    ContentID   string `json:"contentId,omitempty"` // without the angle brackets
    Inline      bool   `json:"inline,omitempty"`    // shown in the text, not listed beside it
}
```

`ParseMessage` keeps every part. A part with no filename gets one made from its position and type, such as `part-3.ics`. A picture the HTML refers to as `cid:…` carries that name in `ContentID` and has `Inline` set. Text parts beyond the first are joined onto `TextBody` and `HTMLBody` in the order they appear, so a signature or a footer added after the body is part of the body.

`ComposeMessage` writes an attachment with `Inline` and a `ContentID` that the HTML body refers to into a `multipart/related` section next to the text, so the picture shows where it was placed. Every other attachment is written as a file.

### SendOptions

Compose parameters for outbound messages.

```go
type SendOptions struct {
    From        Address
    To          []Address
    Cc          []Address
    Bcc         []Address // SMTP envelope only; never written as a header on delivered mail
    Subject     string
    TextBody    string
    HTMLBody    string
    Attachments []Attachment
    InReplyTo   string
    References  []string
    MessageID   string // auto-generated if empty
}
```

### SearchCriteria

Server-side IMAP SEARCH parameters.

```go
type SearchCriteria struct {
    From     string
    To       string
    Subject  string
    Body     string
    Since    *time.Time
    Before   *time.Time
    Unseen   bool
    Flagged  bool
    Keywords []string // IMAP keywords (e.g. "$PendingApproval")
    Limit    int
}
```

### ErrorResponse

Structured error for JSON output in CLI tools.

```go
type ErrorResponse struct {
    Error   bool   `json:"error"`
    Code    string `json:"code"`
    Message string `json:"message"`
}
```

---

## Sentinel Errors

```go
var ErrNotFound         // message/folder not found
var ErrAlreadyExists    // folder already exists
var ErrAuthFailed       // IMAP/SMTP authentication failed
var ErrConnectionFailed // could not connect to server
var ErrSendRejected     // SMTP server rejected the message
var ErrInvalidConfig    // invalid or missing configuration
var ErrUnsupported      // the server cannot do this safely; nothing was changed
var ErrInvalidUID       // UID 0, which names no message; nothing was sent
var ErrPendingApproval  // the draft is waiting for approval; nothing was sent
var ErrDraftIncomplete  // part of the draft could not be read; nothing was sent
var ErrKeywordNotStored // the server did not keep a draft's keyword
```

Use `errors.Is(err, mail.ErrNotFound)` for matching.

---

## IMAP Client

### Construction

```go
func NewIMAPClient(config AccountConfig, logger *slog.Logger) *IMAPClient
```

Creates a client. Call `Connect` before using any methods.

### Connection Lifecycle

```go
func (c *IMAPClient) Connect(ctx context.Context) error
func (c *IMAPClient) Close() error
```

### One Client, One Piece of Work

A client is one connection, and an IMAP connection has one selected mailbox. UIDs mean something only inside it, so a call is a `SELECT` and the commands that follow it, taken together.

Each method that talks to the server holds the connection for that long, and a call from another goroutine waits its turn. So two calls on one client cannot send one's `STORE` or `EXPUNGE` to the folder the other selected. That is a guard against a mistake, not a way to share a client: every call queues behind the slowest one, and the functions that are several calls in a row (`Send`, `SendDraft`, `Archive`, `TrashMessages` and the like) let other calls in between their steps. Use one client for one piece of work, such as one request, and connect another for work that runs at the same time.

`Close` does not wait for a call in progress on another goroutine.

### Contexts

Every method takes a context and returns its error, `context.Canceled` or `context.DeadlineExceeded`, without sending anything when it is already done. A method that changes mail in more than one step looks again before each step: a delete or a flag change that is cancelled after its folder was selected changes nothing, and a move on a server without `MOVE` that is cancelled after the copy does not go on to remove the originals, and says that the messages are in both folders. The one place it does not look is between marking messages `\Deleted` and expunging them, where stopping would leave them to be removed by the next client that expunges.

A command that has been sent is waited for, so the context of a single call does not interrupt a server that is slow to answer. Two things do: the account's `Timeout`, which bounds every read and write, and the context given to `Connect`, which drops the connection when it ends.

### Listing

```go
func (c *IMAPClient) ListFolders(ctx context.Context) ([]Folder, error)
func (c *IMAPClient) SelectableFolders(ctx context.Context) ([]string, error)
func (c *IMAPClient) ListEnvelopes(ctx context.Context, folder string, limit, offset int) ([]Envelope, error)
func (c *IMAPClient) FolderStatus(ctx context.Context, folder string) (FolderStatus, error)
```

`SelectableFolders` is `ListFolders` reduced to the names that can hold messages, dropping the `\Noselect` containers. Nothing else is filtered, so a server with a virtual folder holding copies of everything (Gmail's All Mail) will have it in the list.

`ListEnvelopes` returns newest-first, supporting pagination via `offset`.

`FolderStatus` issues IMAP STATUS, which counts a mailbox without selecting it or fetching anything. Its `Total` and `Unseen` are `*uint32`: STATUS items are optional, and nil records that the server did not answer rather than that the answer was zero.

### Fetching

```go
func (c *IMAPClient) FetchMessage(ctx context.Context, folder string, uid uint32, peek bool) (*Message, error)
func (c *IMAPClient) MessageSize(ctx context.Context, folder string, uid uint32) (int64, error)
```

When `peek` is true, the `\Seen` flag is not set.

`MessageSize` returns the size the server reports for the message (RFC822.SIZE), which is how many bytes `FetchMessage` or `FetchRaw` would bring back. It reads nothing of the message and does not mark it read, so a caller that must not hold a very large message in memory can ask first and decline. A UID or a folder that is not there is `ErrNotFound`; UID 0 is `ErrInvalidUID`.

### Search

```go
func (c *IMAPClient) Search(ctx context.Context, folder string, criteria SearchCriteria) ([]Envelope, error)
```

Server-side IMAP SEARCH. Supports text fields, date ranges, flags, and IMAP keywords. Results are newest first by date (the `Date` header, or the arrival time for a message without one), and `Limit` keeps the newest that many of everything that matched. When more matched than the limit, the date of every match is read to decide, since UID order is not date order.

### Threading

```go
func (c *IMAPClient) FetchThread(ctx context.Context, folders []string, uid uint32) ([]Message, error)
func (c *IMAPClient) FetchThreadWithOptions(ctx context.Context, folders []string, uid uint32, opts ThreadOptions) (Thread, error)

type Thread struct {
    Messages []Message `json:"messages"`
    Warnings []string  `json:"warnings,omitempty"`
}

type ThreadOptions struct {
    MaxMessages        int   // default DefaultThreadMessages (200)
    MaxSearches        int   // default DefaultThreadSearches (2000)
    MaxBytes           int64 // default DefaultThreadBytes (256 MiB)
    DropAttachmentData bool  // keep each attachment's name, type and size, not its bytes
}
```

Reconstructs a conversation by following `In-Reply-To` and `References` headers across multiple folders. Returns messages sorted chronologically, each tagged with the folder it was found in. The message at `uid` is looked up in `folders[0]`. With no folders it looks in `INBOX` and the account's Sent folder, found the way `FindSpecialFolder` finds it.

Expansion is iterative: identifiers found on one message become search terms for the next round, so a chain holds together even where a client truncated `References` and each message names only its parent. An identifier is searched for once, so the walk terminates on its own. IMAP's header search matches substrings, so what it returns are candidates: a message is a member only when one of its own identifiers is the one searched for, whole.

Discovery reads envelopes and the `References` header, never a body. Full messages are fetched once each, only for confirmed members.

The work is bounded by `ThreadOptions`, and by two fixed limits: 16 rounds, and the first 10 and last 40 of the identifiers one message refers to. Whatever a bound or a failure kept out is said in `Thread.Warnings`: a folder that could not be selected or searched, a limit that was reached, a member that could not be read or that did not fit in `MaxBytes`. A thread with no warnings is everything that could be found. A cancelled context is an error, not a short thread.

`FetchThread` is `FetchThreadWithOptions` with the default limits. It returns the messages alone and logs the warnings at `Warn`, so a caller that acts on what a thread does not contain should use `FetchThreadWithOptions` and read them.

### Flag Operations

```go
func (c *IMAPClient) MarkRead(ctx context.Context, folder string, uid uint32) error
func (c *IMAPClient) MarkReadBatch(ctx context.Context, folder string, uids []uint32) error
func (c *IMAPClient) MarkUnread(ctx context.Context, folder string, uid uint32) error
func (c *IMAPClient) MarkUnreadBatch(ctx context.Context, folder string, uids []uint32) error
func (c *IMAPClient) FlagBatch(ctx context.Context, folder string, uids []uint32) error
func (c *IMAPClient) UnflagBatch(ctx context.Context, folder string, uids []uint32) error
func (c *IMAPClient) AddKeyword(ctx context.Context, folder string, uids []uint32, keyword string) error
func (c *IMAPClient) RemoveKeyword(ctx context.Context, folder string, uids []uint32, keyword string) error
func (c *IMAPClient) FetchFlags(ctx context.Context, folder string, uid uint32) ([]string, error)
```

### Message Operations

```go
func (c *IMAPClient) DeleteMessage(ctx context.Context, folder string, uid uint32) error
func (c *IMAPClient) DeleteMessages(ctx context.Context, folder string, uids []uint32) error
func (c *IMAPClient) MoveMessage(ctx context.Context, uid uint32, from, to string) error
func (c *IMAPClient) MoveMessages(ctx context.Context, uids []uint32, from, to string) error
func (c *IMAPClient) AppendMessage(ctx context.Context, folder string, message []byte, flags []string) (uint32, error)
func (c *IMAPClient) CheckUIDsExist(ctx context.Context, folder string, uids []uint32) ([]uint32, error)
func (c *IMAPClient) FetchRaw(ctx context.Context, folder string, uid uint32, peek bool) ([]byte, error)
func (c *IMAPClient) ListEnvelopePage(ctx context.Context, folder string, limit, offset int) (EnvelopePage, error)
func (c *IMAPClient) SearchPage(ctx context.Context, folder string, criteria SearchCriteria) (EnvelopePage, error)
func (c *IMAPClient) SearchFoldersPage(ctx context.Context, folders []string, criteria SearchCriteria) (EnvelopePage, error)
```

`MoveMessages` uses the server's MOVE. Where there is none it copies, waits for the copy to succeed, and only then marks the originals `\Deleted` and expunges exactly those UIDs, so a failed copy leaves the source untouched. That last step, like `DeleteMessages`, needs UID EXPUNGE (UIDPLUS or IMAP4rev2). A server without it gets `ErrUnsupported` before anything is sent, since the alternative is a plain EXPUNGE that removes every message in the folder marked `\Deleted` by anyone.

`AppendMessage` returns the server-assigned UID (via UIDPLUS). On a server that does not report one it returns 0 with a nil error, meaning saved with the UID unknown. `SaveDraft` goes one step further and looks the draft up by its Message-ID, returning 0 only if that finds nothing. When the server refuses a message outright, over size or quota, the error carries the server's answer and the connection is closed by the IMAP library; reconnect before using the client again.

UIDs start at 1. Every call that takes a UID refuses 0 with `ErrInvalidUID` before sending anything, because a 0 in a UID set reaches the server as `*`, its newest message. `CheckUIDsExist` returns the subset of UIDs that exist in the folder.

`SearchFoldersPage` runs one search over several folders and merges the results, newest first by date like a single-folder search, and limited across the merge rather than per folder. `Total` counts every match in every folder. The folders are searched in turn on the one connection, IMAP having a single selected mailbox. Every `Envelope` carries its `Folder`, which a merged result cannot be acted on without: a UID identifies a message only inside one mailbox.

`FetchRaw` returns the message source unparsed, for archiving a `.eml`, forwarding whole, or inspecting a message that `FetchMessage` cannot make sense of.

`ListEnvelopePage` and `SearchPage` return an `EnvelopePage`, which is the same envelopes plus a `Total`: how many the folder holds, or how many matched, before the limit was applied. `ListEnvelopes` and `Search` are those two with the total dropped, kept because most callers do not need it. The count is free either way, since SELECT and UID SEARCH report it regardless.

### Folder Operations

```go
func (c *IMAPClient) CreateFolder(ctx context.Context, name string) error
func (c *IMAPClient) RenameFolder(ctx context.Context, oldName, newName string) error
func (c *IMAPClient) DeleteFolder(ctx context.Context, name string) error
func (c *IMAPClient) FolderExists(ctx context.Context, name string) (bool, error)
func (c *IMAPClient) EnsureFolder(ctx context.Context, name string) error
func (c *IMAPClient) FindSpecialFolder(ctx context.Context, attr string) (string, error)
func (c *IMAPClient) DraftsFolder(ctx context.Context) (string, error)
```

`FindSpecialFolder` looks up server-advertised special-use folders by attribute (e.g. `\\Archive`, `\\Sent`, `\\Drafts`, `\\Trash`). What the server advertises wins; conventional English names are only tried when it advertises nothing, since they are wrong on a localized account. They are tried at the top level, directly under the inbox (`INBOX.Trash`), and under the prefix of the personal namespace the server reports.

`DraftsFolder` names the folder drafts are kept in: the override, else what the server advertises or lists under a conventional name, else `Drafts` for a server that has none yet, with the personal namespace's prefix in front on a server that has one (`INBOX.Drafts`). A LIST that fails is returned as an error and never answered with a guess, because on an account whose drafts are in `Utkast` a folder called `Drafts` can be an unrelated one holding other messages under the same UIDs. `SaveDraft`, `TrashMessages` and `Archive` follow the same rule for the folder they file in. Look the folder up once and use that name for everything done to one draft.

---

## SMTP

```go
func SmtpDeliver(ctx context.Context, config AccountConfig, from string, composedMsg []byte, recipients []string, logger *slog.Logger) error
```

Delivers a pre-composed RFC 2822 message via SMTP. The `from` parameter is the envelope sender (may differ from the header From for plus addressing).

---

## MIME

### Parsing

```go
func ParseMessage(r io.Reader) (*Message, error)
```

Parses a raw RFC 2822 message into a `Message`. Walks MIME multipart structure, extracts `text/plain`, `text/html`, and attachments.

Parsing is best-effort and reports what it could not do cleanly in `Message.Warnings`. A body that stops part way keeps the bytes that did arrive, a charset or transfer encoding with no decoder is read raw rather than refused, whether it labels the whole message or one part of a multipart, and a part that cannot be read at all is skipped. An error is returned only when nothing can be recovered, so a non-nil `*Message` with a non-empty `Warnings` is the normal way damage is reported. Callers acting on the body should check it.

### Composing

```go
func ComposeMessage(opts SendOptions) ([]byte, error)
```

Builds a complete RFC 2822 message from `SendOptions`. Generates MIME multipart when attachments are present, sets proper headers (Date, Message-ID, MIME-Version, Content-Type).

No `Bcc` header is written. Blind-copied recipients belong in the SMTP envelope, which `Send` populates from `SendOptions.Bcc`; writing the header would disclose them to every other recipient. Copies that stay on the server (Sent, Drafts) do keep the header so the sender retains a record.

A non-empty `HTMLBody` produces `multipart/alternative`. When `TextBody` is empty the plain-text half is derived from the markup rather than sent blank, since a `multipart/alternative` with nothing in its text part reads as an empty message in any client that will not render HTML. A `TextBody` that was supplied is always preferred.

---

## High-Level Operations

Convenience functions that combine IMAP and SMTP operations.

```go
func Send(ctx context.Context, account AccountConfig, imap *IMAPClient, opts SendOptions, saveToSent bool, logger *slog.Logger) error
```

Composes, delivers via SMTP, and optionally saves a copy to the Sent folder. Blind-copied recipients are delivered via the SMTP envelope; only the archived Sent copy carries a `Bcc` header.

```go
func BuildReply(account AccountConfig, original *Message, body string, replyAll bool, quoteOriginal bool) SendOptions
func BuildForward(account AccountConfig, original *Message, to []Address, body string) SendOptions
func BuildReplyHTML(account AccountConfig, original *Message, textBody, htmlBody string, replyAll bool, quoteOriginal bool) SendOptions
func BuildForwardHTML(account AccountConfig, original *Message, to []Address, textBody, htmlBody string) SendOptions
```

Pure functions — construct `SendOptions` for reply/forward with correct headers, quoting, and attachments. No I/O. Pass the result to `Send`.

Use the `HTML` builders when the answer has an HTML version. They put the answer and the quoted original into both parts, and an answer given only as HTML gets a plain-text version first. Setting `HTMLBody` on the result of `BuildReply` yourself leaves the plain-text part holding the quote alone, because composing only derives the text from the HTML when there is no text at all.

```go
func Archive(ctx context.Context, imap *IMAPClient, folder string, uids []uint32) error
```

Moves messages to the Archive folder, creating it if it doesn't exist.

```go
func SaveDraft(ctx context.Context, imap *IMAPClient, opts SendOptions, keywords ...string) (uint32, error)
func SendDraft(ctx context.Context, account AccountConfig, imap *IMAPClient, uid uint32, logger *slog.Logger) (SendResult, error)
func SendDraftWithOptions(ctx context.Context, account AccountConfig, imap *IMAPClient, uid uint32, sendOpts SendDraftOptions, logger *slog.Logger) (SendResult, error)
```

`SaveDraft` saves to Drafts with `\Draft` and `\Seen` flags, plus optional IMAP keywords (e.g. `KeywordPendingApproval`). Returns server-assigned UID.

When keywords are given, `SaveDraft` reads the saved draft's flags back and checks they are there, because a server that does not store keywords accepts the message all the same. If one is missing, or the draft cannot be found to check, the error wraps `ErrKeywordNotStored`. The unmarked draft is removed again; if that fails too, its UID is returned with the error and the message says where it is.

`SendDraft` always files a copy in Sent. `SendDraftWithOptions` takes a `SendDraftOptions` to decide that, which is the choice `Send` takes as an argument. Both remove the draft once it is delivered, since declining to archive a message is not declining to send it. The returned `SendResult` carries the message id and any warnings from the steps after delivery.

```go
type SendDraftOptions struct {
    SaveToSent bool // file a copy in Sent after delivery
    Force      bool // send even if the draft is marked KeywordPendingApproval
    Folder     string // where the draft is; empty means DraftsFolder, looked up now
}
```

The approval check, the message that is sent and the draft that is removed all use one folder. A caller that lists drafts or checks one before sending passes the folder it used as `Folder`, so that the draft it looked at is the one that goes:

```go
drafts, err := client.DraftsFolder(ctx)
// ... show the draft at uid in drafts, let someone approve it ...
res, err := mail.SendDraftWithOptions(ctx, account, client, uid,
    mail.SendDraftOptions{SaveToSent: true, Force: true, Folder: drafts}, logger)
```

Two kinds of draft are refused before anything is delivered, and are left where they are:

- A draft marked `KeywordPendingApproval`, unless `Force` is set: `ErrPendingApproval`. `SendDraft` has no way to set `Force`, so it never sends a pending draft. To approve and send, either remove the keyword with `RemoveKeyword` and send, or call `SendDraftWithOptions` with `Force: true`.
- A draft that `ParseMessage` reported warnings for: `ErrDraftIncomplete`. What is sent is rebuilt from what was read and the draft is then removed, so sending one that was read only in part would lose the rest for good.

`KeywordPendingApproval` is a workflow marker, not a security boundary. It keeps a draft from going out by accident, and any code holding the account's credentials can clear it or force past it. An approval that an agent must not be able to give itself has to be enforced by what the agent is allowed to call, not by this keyword.

---

## Threading Utilities

```go
func BuildReplyHeaders(original *Message) (inReplyTo string, references []string)
func StripSubjectPrefix(subject string) string
func ReplySubject(original string) string   // "Re: <stripped subject>"
func ForwardSubject(original string) string // "Fwd: <stripped subject>"
func QuoteBody(original *Message) string
func QuoteBodyHTML(original *Message) string
```

`BuildReplyHeaders` generates correct `In-Reply-To` and `References` chains for Gmail and Apple Mail threading compatibility.

`QuoteBodyHTML` is `QuoteBody` for the HTML half of a reply or forward. The original is quoted as text, escaped into a `<pre>` inside a `<blockquote>`: its plain-text body, or the text of its HTML when it has no other. None of the original's markup is carried into the quote. A caller that wants a formatted quote has to sanitise `original.HTMLBody` with a real HTML parser itself.

`QuoteBody` formats the original message as a quoted reply block, falling back to stripped HTML if no plain text body exists.

---

## Address Utilities

```go
func NormalizeAddress(addr string) string       // "user+tag@domain" → "user@domain"
func NormalizeAddressLower(addr string) string  // same, lowercased
func ParsePlusAddress(addr string) (local, tag, domain string)
func GenerateMessageIDFor(address string) string
func GenerateMessageID() string // deprecated
```

`GenerateMessageIDFor` roots the Message-ID in the sender's own domain, which is the domain RFC 5322 asks for. `GenerateMessageID` has no sender to derive one from and falls back to a fixed domain; it once used the machine's hostname, which put the name of the sending host into a header every recipient keeps. `Send`, `SendDraft` and `ComposeMessage` all use the sender's domain and need no help from either.

---

## Usage Example

```go
package main

import (
    "context"
    "log/slog"
    "os"

    "github.com/lgforsberg/bifrost/mail"
)

func main() {
    logger := slog.New(slog.NewTextHandler(os.Stderr, nil))

    account := mail.AccountConfig{
        Address:  "you@example.com",
        IMAPHost: "imap.example.com", IMAPPort: 993,
        SMTPHost: "smtp.example.com", SMTPPort: 587,
        Password: "...",
    }

    client := mail.NewIMAPClient(account, logger)
    ctx := context.Background()

    if err := client.Connect(ctx); err != nil {
        panic(err)
    }
    defer client.Close()

    // List recent messages
    envelopes, _ := client.ListEnvelopes(ctx, "INBOX", 10, 0)

    // Read a message without marking it as seen
    msg, _ := client.FetchMessage(ctx, "INBOX", envelopes[0].UID, true)

    // Reply
    opts := mail.BuildReply(account, msg, "Thanks!", false, true)
    mail.Send(ctx, account, client, opts, true, logger)
}
```
