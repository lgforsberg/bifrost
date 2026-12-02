# Bifrost

A fast, scriptable command-line email client — and the Go library it's built on.

Bifrost speaks IMAP, SMTP, and MIME against any standards-compliant mail provider.
The CLI is purpose-built for non-interactive and agent-driven use: no TTY assumptions,
no editor spawning, no interactive prompts, and structured `--json` output on every command.

```
bifrost inbox --limit 10
bifrost --json search --unread | jq '.[].subject'
echo "On it." | bifrost reply 42
```

Website: [bifrost-mail.com](https://bifrost-mail.com)

[![CI](https://github.com/lgforsberg/bifrost/actions/workflows/ci.yml/badge.svg)](https://github.com/lgforsberg/bifrost/actions/workflows/ci.yml)
[![Go Reference](https://pkg.go.dev/badge/github.com/lgforsberg/bifrost.svg)](https://pkg.go.dev/github.com/lgforsberg/bifrost)

## Features

- **IMAP** — folder management, envelope listing with pagination, message fetch, move/delete/flag, server-side `SEARCH`
- **SMTP** — RFC 2822 composition, MIME multipart with attachments, plus-address (`user+tag@`) envelope handling
- **Threading** — reconstruct conversations across folders via `In-Reply-To`/`References`; reply/forward headers compatible with Gmail and Apple Mail
- **Drafts** — save/list/send/delete, with an optional approval keyword workflow
- **Multi-account** — flexible account matching, per-account folder overrides
- **JSON everywhere** — machine-readable output and structured error codes for scripting and automation
- **Reusable library** — the same engine that powers the CLI is importable as `github.com/lgforsberg/bifrost/mail`

## Install

```bash
go install github.com/lgforsberg/bifrost/cmd/bifrost@latest
```

Or build from source:

```bash
git clone https://github.com/lgforsberg/bifrost
cd bifrost
make build      # produces ./bin/bifrost
```

Requires Go 1.25 or newer.

## Quick start

```bash
# 1. Generate a config template
bifrost config init

# 2. Edit ~/.bifrost/config.json with your account details

# 3. Go
bifrost inbox
```

## Configuration

Config file: `~/.bifrost/config.json` (override with `--config PATH` or the `BIFROST_CONFIG` env var).
Run `bifrost config init` to generate a template.

```json
{
  "defaults": {
    "quoteReplies": true,
    "peekOnRead": false,
    "saveToSent": true,
    "sentFolder": "",
    "draftsFolder": "",
    "trashFolder": "",
    "archiveFolder": "",
    "timeout": ""
  },
  "accounts": [
    {
      "address": "you@example.com",
      "displayName": "Your Name",
      "default": true,
      "imap": { "host": "imap.example.com", "port": 993, "encryption": "tls" },
      "smtp": { "host": "smtp.example.com", "port": 587, "encryption": "starttls" },
      "password": "",
      "passwordFile": "~/.bifrost/pass-you@example.com",
      "sentFolder": "",
      "draftsFolder": "",
      "trashFolder": "",
      "archiveFolder": ""
    }
  ]
}
```

**Default options:**

| Option | Default | Description |
|--------|---------|-------------|
| `quoteReplies` | `true` | Include quoted original in replies |
| `peekOnRead` | `false` | If true, `read` won't mark messages as seen by default |
| `saveToSent` | `true` | Save sent messages to the Sent folder |
| `sentFolder` | `""` | Override Sent folder name (auto-detected via IMAP if empty) |
| `draftsFolder` | `""` | Override Drafts folder name (auto-detected via IMAP if empty) |
| `trashFolder` | `""` | Override Trash folder name (auto-detected via IMAP if empty) |
| `archiveFolder` | `""` | Override Archive folder name (auto-detected via IMAP if empty) |
| `timeout` | `""` | Bound on any single network wait, as a duration such as `"10s"` |

Leave the folder overrides empty unless you need them. Bifrost otherwise asks the server which folder is which, via the IMAP special-use attributes, which is correct on localized and renamed accounts too. On a server that marks none, it looks for the conventional English names (`Trash`, `Sent`, `Drafts`, `Archive`, `Junk` and a few variants): at the top level, directly under the inbox (`INBOX.Trash`), and under the personal namespace the server reports.

An override wins over the server's answer. Commands that file mail somewhere (`archive`, `delete`, `draft save`) create the folder if it is missing, just as they do with the conventional name, so an account can be configured before the folders exist. A conventional name is created where the server keeps folders, which on some servers is under the inbox (`INBOX.Trash`); an override is used exactly as written. Filing the copy in Sent is the exception: it creates nothing, and a missing folder is reported as a warning on an otherwise successful send.

**Account fields:**

| Field | Required | Description |
|-------|----------|-------------|
| `address` | Yes | Email address (also used as IMAP/SMTP username) |
| `displayName` | No | Display name for the From header |
| `default` | No | Mark this account as the default |
| `imap.host` | Yes | IMAP server hostname |
| `imap.port` | No | IMAP port (default: 993) |
| `imap.encryption` | No | `tls` (default), `starttls`, or `none` |
| `smtp.host` | Yes | SMTP server hostname |
| `smtp.port` | No | SMTP port (default: 587) |
| `smtp.encryption` | No | `starttls` (default), `tls`, or `none` |
| `password` | * | Inline password |
| `passwordFile` | * | Path to a file containing the password (tilde-expanded) |
| `authMechanism` | * | `xoauth2` or `oauthbearer` instead of a password |
| `tokenCommand` | * | Command that prints an OAuth2 access token, as an argv array |
| `sentFolder` | No | Override this account's Sent folder |
| `draftsFolder` | No | Override this account's Drafts folder |
| `trashFolder` | No | Override this account's Trash folder |
| `archiveFolder` | No | Override this account's Archive folder |
| `timeout` | No | Override this account's network timeout |

\* An account authenticates one way or the other. Either set one of `password` or `passwordFile`, where a `passwordFile` keeps the secret out of the config, or set both `authMechanism` and `tokenCommand` for OAuth2. Mixing the two is rejected rather than silently resolved, so the config cannot claim one thing while another happens.

The four folder overrides can be set per account as well as in `defaults`. An account's own value wins, and anything it leaves out falls back to the default, which matters when two accounts are on providers that name their folders differently. `timeout` works the same way.

**Network timeouts.** Left empty, Bifrost allows 30 seconds to open a connection and 60 seconds of silence on any single read or write. The second is an idle timeout, not a total one, so a large attachment is fine as long as bytes keep moving.

Set `timeout` and that one number replaces both, on the reading that naming a single figure means no individual wait should exceed it. `--timeout` does the same for one invocation and beats the config:

```bash
bifrost --timeout 5s --json inbox
```

Shorter suits an agent that would rather fail and retry than wait; longer suits a slow link or a server that takes its time on a large mailbox. A timeout of zero is rejected rather than taken to mean "wait forever", since it is much likelier to be a mistake.

### OAuth2

Gmail and Microsoft 365 have retired password authentication for IMAP and SMTP, so those accounts need a token. Set `authMechanism` to `xoauth2` and give Bifrost a command that prints one:

```json
{
  "address": "you@gmail.com",
  "imap": { "host": "imap.gmail.com", "port": 993, "encryption": "tls" },
  "smtp": { "host": "smtp.gmail.com", "port": 587, "encryption": "starttls" },
  "authMechanism": "xoauth2",
  "tokenCommand": ["~/.bifrost/gmail-token", "you@gmail.com"]
}
```

**Bifrost does not acquire tokens itself.** It runs your command before each connection and reads an access token from its standard output. That is the whole design, and it is deliberate. Acquiring a token means provider-specific endpoints, a client registration, the right scopes, and a browser consent step at least once, after which a refresh token has to be kept somewhere safe. Doing that internally would make Bifrost a secrets store, tie it to particular providers, and require it to prompt, which it never does. A command instead composes with whatever already holds your credentials: `gcloud`, `az`, a password manager's CLI, or a small refresher on a timer.

The contract for the command is deliberately narrow:

| Rule | Why |
|------|-----|
| Given as an argv array, never a shell string | No quoting rules to get wrong, and no shell interpretation of a config value |
| Prints the access token alone on stdout | Surrounding whitespace is trimmed; a second line is an error rather than a credential |
| Exits non-zero to fail | Bifrost reports how it ended. What it wrote to stderr is shown with `--verbose` and is otherwise kept out of the error, since a helper's diagnostics can contain a credential |
| Gets no stdin, and must not prompt | Bifrost never blocks on input, and its own stdin may be a message body being piped in |
| Must finish inside the account's `timeout` or `--timeout`, or 30 seconds | A helper that waits would hang the command with nothing coming to unblock it. It is stopped at the deadline, and anything it started that still holds its output is given two more seconds |

The first element is tilde-expanded, so `~/.bifrost/gmail-token` works.

**Which mechanism.** Use `xoauth2` unless you know otherwise. It is what Microsoft documents for IMAP and SMTP and the only one it accepts, and Gmail takes it too, so one setting covers both. `oauthbearer` is the standardised mechanism (RFC 7628) and is there for servers that offer it instead.

**Scopes** are the usual reason a token is refused. Gmail wants `https://mail.google.com/`; the narrower `gmail.send` scope is not enough for IMAP. Microsoft 365 wants `https://outlook.office.com/IMAP.AccessAsUser.All` and `https://outlook.office.com/SMTP.Send`.

Errors here try to point at the right thing, because the failures look alike and are fixed in different places. A server that never offered the mechanism says so and lists what it does offer. A helper that fails is reported as a helper failure, not as a bad credential, and `--verbose` shows what it printed. And when a token is refused, the server's explanation is quoted, which is normally where the missing scope is named:

```
login as you@gmail.com: NO ... (server said: {"status":"400","schemes":"Bearer","scope":"https://mail.google.com/"}): authentication failed
```

## CLI reference

### Global options

Global flags **must** appear before the command name (`config init` also accepts `--config` after it):

```
bifrost [global options] <command> [command options] [arguments]
```

| Flag | Description |
|------|-------------|
| `--account NAME` | Use a specific account (case-insensitive partial match) |
| `--json` | All output as JSON to stdout (camelCase fields) |
| `--verbose` | Debug logging to stderr, and what a failing token command printed. The log counts a message's recipients and does not name them |
| `--config PATH` | Config file path (default: `~/.bifrost/config.json`, env: `BIFROST_CONFIG`) |
| `--timeout DURATION` | Bound on any single network wait, and on the token command, e.g. `10s`; overrides the config |

`--flag value` and `--flag=value` are both accepted, with one dash or two. A flag that takes a value and is given none, or given an empty one, is a usage error rather than a silent fallback to the default: `--account "$ACCT"` with the variable unset stops rather than sending from whichever account happens to be first.

### Exit codes

| Code | Meaning |
|------|---------|
| `0` | Success, including anything that asked for usage |
| `1` | Operational error (network, IMAP, SMTP, not found, etc.) |
| `2` | Usage error (bad flags, missing arguments, invalid config) |

Asking what a command takes is not a mistake, so `bifrost inbox --help` and `bifrost folder help` exit 0, while getting the invocation wrong still exits 2. Usage text goes to stderr in both cases, which is where the flag package puts it.

Help also works without a usable config. Finding out what a command takes should not require an account, so a missing or broken config file is only reported when something actually needs it.

### Error format

With `--json`, errors are returned as structured JSON to stdout:

```json
{"error": true, "code": "NOT_FOUND", "message": "message uid 999 in INBOX: not found"}
```

Without `--json`, errors print to stderr as `error: <message>`.

Output without `--json` is for reading on a terminal, and a terminal obeys control characters. A subject, a name, an attachment's filename and a body are written by whoever sent the mail, so in that output every control character in them is replaced by a visible stand-in (`␛` for escape, `␊` for a line break inside a subject). A body keeps its line breaks and tabs. `--json` escapes them as JSON does, and `read --raw` writes the message's bytes untouched.

| Code | Meaning |
|------|---------|
| `NOT_FOUND` | Message UID or resource doesn't exist |
| `ALREADY_EXISTS` | Folder already exists |
| `AUTH_FAILED` | IMAP/SMTP authentication failed |
| `CONNECTION_FAILED` | Could not connect to server |
| `SEND_REJECTED` | SMTP server rejected the message |
| `PENDING_APPROVAL` | Draft is still tagged `$PendingApproval` |
| `KEYWORD_NOT_STORED` | The server did not keep `$PendingApproval` on a draft saved with `--approval`; the message says whether a copy was left |
| `DRAFT_INCOMPLETE` | Part of the draft could not be read, so it was not sent; the draft is untouched |
| `UNSUPPORTED` | The server lacks an extension the operation needs to be safe; nothing was changed |
| `CONFIG_ERROR` | Invalid or missing configuration |
| `USAGE_ERROR` | Bad command-line usage, including a UID of `0`, which names no message (exit code 2) |
| `INTERRUPTED` | Aborted by SIGINT before completing |
| `UNKNOWN` | Unclassified operational error |

### Commands

| Command | Description |
|---------|-------------|
| `inbox` | List messages in a folder |
| `read` | Read a message by UID |
| `search` | Search messages (server-side IMAP SEARCH) |
| `thread` | View a conversation thread |
| `send` | Compose and send a message |
| `reply` | Reply to a message |
| `forward` | Forward a message |
| `delete` | Delete messages |
| `archive` | Archive messages |
| `move` | Move messages to another folder |
| `mark-read` / `mark-unread` | Change read state |
| `flag` / `unflag` | Set or clear the `\Flagged` marker |
| `folder` | Manage folders (list, status, create, rename, delete) |
| `accounts` | List configured accounts |
| `draft` | Manage drafts (save, update, list, send, approve, delete) |
| `config` | Configuration management (init) |
| `version` / `help` | Version and usage |

`version` reports the commit it was built from as well as the version, and says so when the tree had uncommitted changes, which is what makes a bug report from a local build placeable:

```console
$ bifrost version
bifrost 1.20.0 (db07a1ba22f2, modified)

$ bifrost --json version
{"version": "1.20.0", "revision": "db07a1ba22f2...", "modified": true}
```

A binary from `go install` carries no commit and prints the version alone.

#### `inbox` — List messages

```
bifrost inbox [--folder FOLDER] [--limit N] [--offset N] [--with-total]
```

| Flag | Default | Description |
|------|---------|-------------|
| `--folder` | `INBOX` | Folder to list |
| `--limit` | `20` | Max messages to return |
| `--offset` | `0` | Skip N newest messages (for pagination) |
| `--with-total` | `false` | Report how many the folder holds (see [Knowing when there is more](#knowing-when-there-is-more)) |

JSON output: array of envelope objects.

#### `read` — Read a message

```
bifrost read [--folder FOLDER] [--peek] [--raw] [--with-attachment-data] [--save-attachments DIR] <uid>
```

| Flag | Default | Description |
|------|---------|-------------|
| `--folder` | `INBOX` | Folder containing the message |
| `--peek` | `false` | Don't mark the message as read |
| `--raw` | `false` | Write the RFC 822 source instead of the parsed message |
| `--with-attachment-data` | `false` | Include attachment bytes in JSON output |
| `--save-attachments` | — | Save attachments to the given directory |

By default `read` marks the message seen. Use `--peek` (or `peekOnRead: true`) to read without side effects.

Attachment bytes are left out of the JSON unless you ask for them: base64 makes a single PDF larger than the message carrying it. Each attachment's `filename`, `contentType` and `size` are always reported, so you can see what is there and then use `--save-attachments` to write the files, or `--with-attachment-data` to inline them. (`--no-attachments` still works and is now redundant.)

Every part of the message that is not its text is listed as an attachment: files, pictures shown in the text, invitations. A picture the HTML refers to has `"inline": true` and its `contentId`, the name the HTML uses for it after `cid:`. A part the sender gave no filename is listed under one made from its position and type, such as `part-3.ics`.

`--save-attachments` reduces each sender-supplied filename to a bare file name, so an attachment can never be written outside the given directory. Nothing already in the directory is written to: each file is created new, and a name that is taken, by another attachment of the same message or by anything that was there before, gets a numeric suffix (`report.pdf`, `report-1.pdf`). A link in the directory is never followed. Files are written mode 0600 into a directory created 0700.

Because the name on disk can differ from the one in the message, the JSON result gains a `savedAttachments` array, one `{"filename": "report.pdf", "path": "DIR/report-1.pdf"}` per file in the order of `attachments`. Table mode prints a `Saved:` line for each.

##### Raw source

`--raw` writes the message exactly as the server holds it, with no parsing in between:

```bash
bifrost read --raw 42 > message.eml
```

Nothing is added around the bytes, so the file opens in any mail client. This is the view to reach for when archiving, when forwarding a message whole, and above all when a message does not parse: it is the only one that cannot be wrong about what arrived.

With `--json` the source comes back base64-encoded, as `{"uid":42,"folder":"INBOX","size":2048,"raw":"..."}`. RFC 822 source is not required to be valid UTF-8, and a JSON string would silently replace whatever is not. Attachment bytes are encoded the same way for the same reason.

`--raw` never parses, so it has no attachments to write and refuses `--save-attachments` rather than leaving the directory empty. It still honours `--peek`.

##### Damaged messages

Parsing is best-effort, and it tells you when it had to be. A message cut off in transit yields the bytes that did arrive; one labelled with a charset or transfer encoding Bifrost cannot decode is read as raw bytes rather than refused, an attachment inside such a part included; a part that cannot be read at all is skipped. Every such case is listed in `warnings`, which is absent from the JSON for the overwhelming majority of mail:

```json
{
  "subject": "Quarterly report",
  "textBody": "Please see the attach",
  "warnings": ["text/plain part truncated after 21 bytes: unexpected EOF"]
}
```

In table mode the warnings go to stderr, so a piped body is still just a body. A truncated attachment is reported and kept rather than withheld, since a partial file is sometimes usable and one that silently disappears tells you nothing. Treat a message carrying warnings as incomplete before replying to it or filing it away. `thread` reports the same warnings per message.

#### `search` — Server-side IMAP search

```
bifrost search [--folder FOLDER]... [--all-folders] [--from X] [--to X] [--subject X] [--body X]
               [--since YYYY-MM-DD] [--before YYYY-MM-DD] [--unread] [--flagged]
               [--keyword KEYWORD]... [--limit N] [--with-total]
```

At least one search criterion is required.

| Flag | Default | Description |
|------|---------|-------------|
| `--folder` | `INBOX` | Folder to search, repeatable |
| `--all-folders` | `false` | Search every folder that can be selected |
| `--from` / `--to` / `--subject` / `--body` | — | Header and full-text matches |
| `--since` / `--before` | — | Date range |
| `--unread` | `false` | Only unseen messages |
| `--flagged` | `false` | Only flagged messages |
| `--keyword` | — | IMAP keyword, repeatable; a message must carry all of them |
| `--limit` | `50` | Max results |
| `--with-total` | `false` | Report how many matched (see [Knowing when there is more](#knowing-when-there-is-more)) |

`--keyword` is how you find the drafts `draft save --approval` tagged:

```bash
bifrost --json search --folder Drafts --keyword '$PendingApproval'
```

Quote the keyword in a shell, or `$PendingApproval` expands to nothing.

##### Searching more than one folder

`--folder` repeats, and `--all-folders` covers everything the server will let us select:

```bash
bifrost --json search --subject invoice --folder INBOX --folder Archive
bifrost --json search --subject invoice --all-folders
```

Every result carries the folder it came from. That is not decoration: a UID only means something inside one mailbox, so `read`, `move` and the rest need it to act on a merged result.

```bash
bifrost --json search --subject invoice --all-folders |
  jq -r '.[] | "\(.folder)\t\(.uid)\t\(.subject)"'
```

Results are ordered by date, newest first, whether one folder is searched or several, so the first result is always the most recent match. The date is the message's own `Date` header (when the server received it, for a message without one), not its UID: an imported or moved message has a new UID and its old date. `--limit` is applied to that order and to the merged set, so `--limit 10` gives the ten most recent matches across all the folders rather than ten from each. To find them the dates of every match are read, which on a search that matches tens of thousands of messages takes noticeably longer than the search itself. With `--with-total`, `total` counts every match everywhere.

The folders are searched one after another on the same connection, IMAP having one selected mailbox at a time, so an account with many folders takes proportionally longer. `--all-folders` and `--folder` ask for different things and cannot be combined.

Nothing is quietly excluded from `--all-folders` except folders the server marks unselectable, which cannot be searched at all. On a server that presents a virtual folder holding copies of everything, as Gmail's All Mail does, each message will be found twice: once where it lives and once there. Name the folders you want with `--folder` to avoid it.

#### Knowing when there is more

`inbox` and `search` return a bare array, so a page that comes back full looks the same as one that found exactly that many. `--with-total` wraps the result to say how many there were:

```bash
bifrost --json inbox --limit 20 --with-total
```

```json
{
  "total": 137,
  "limit": 20,
  "offset": 0,
  "messages": [ ... ]
}
```

For `inbox`, `total` is how many messages the folder holds; for `search`, how many matched before `--limit` cut the result down. There is more to fetch when `offset + len(messages) < total`. Both numbers are already known by the time the page is built, so the flag costs no extra round trip.

The wrapper is opt-in because the bare array is what every existing script reads, and because `bifrost --json inbox | jq '.[].subject'` is worth keeping. Ask for the total when you are paging or deciding whether to narrow a query, and ignore it otherwise. `search` has no `--offset` yet, so there `total` tells you to narrow the query rather than to page.

#### `thread` — View conversation thread

```
bifrost thread [--folders FOLDER1,FOLDER2,...] [--with-warnings] [--with-attachment-data] <uid>
```

Reconstructs a conversation by following `References`/`In-Reply-To` across the given folders. With no `--folders` it looks in `INBOX` and the account's Sent folder, whatever that is called: the `sentFolder` override, the folder the server marks, or a conventional name. The UID is looked up in the first folder. JSON output is chronological, each message tagged with its `folder`. Attachment bytes are excluded by default, as in `read`.

Following is iterative: identifiers found on one message are searched for in turn, so a conversation holds together even where a client has truncated `References` and each message names only its immediate parent. A message belongs when one of its identifiers is the one searched for, whole: `a@example.org` does not bring in the thread around `ba@example.org`.

The work is bounded: 200 messages, 2000 searches, 256 MiB of message source, and the first 10 and last 40 of the identifiers any one message refers to. When a bound is reached, or a folder cannot be searched, the thread may be missing messages, and `thread` says so: a line `warning: thread may be incomplete: …` on stderr for each reason, in both output modes. A thread with no warning is everything that could be found. An interrupted `thread` is an error, never a short thread.

To have the reasons in the result, pass `--with-warnings`. The JSON is then an object with `messages` and `warnings`, where `warnings` is `[]` for a complete thread:

```json
{"messages": [...], "warnings": ["folder \"Sent\" could not be searched: ..."]}
```

Check it before acting on what a thread does not contain, such as concluding that nobody replied.

#### `send` — Compose and send

```
bifrost send --to ADDR [--to ADDR...] --subject TEXT [--cc ADDR...] [--bcc ADDR...]
             [--from ADDR] [--body TEXT | --body-file PATH] [--body-html TEXT | --body-html-file PATH]
             [--attach PATH...] [--no-save]
```

| Flag | Required | Description |
|------|----------|-------------|
| `--to` | Yes | Recipient (repeatable) |
| `--subject` | Yes | Message subject |
| `--cc` / `--bcc` | No | Additional recipients (repeatable) |
| `--from` | No | Override From address (e.g. `user+tag@domain`) |
| `--body` / `--body-file` | No | Message body (see [Body input](#body-input)) |
| `--body-html` / `--body-html-file` | No | HTML body, sent alongside the plain text one (see [HTML bodies](#html-bodies)) |
| `--attach` | No | Attachment file path (repeatable) |
| `--no-save` | No | Don't save a copy to Sent |

An address is written bare, `bob@example.com`, or with a name, `"Bob Builder <bob@example.com>"`. A recipient flag also takes several separated by commas, `--to "a@example.com, b@example.com"`, as well as being repeatable. `--from` takes one address; a name given with it replaces the account's display name. The same holds for `forward` and `draft save`/`update`, and for `--from` on `reply`. A value that is not an address is a `USAGE_ERROR` (exit 2) naming the flag and the value, raised before anything is sent or saved.

JSON output: `{"status": "sent", "messageId": "uuid@your-domain.example"}`. The right hand side of the Message-ID is the sender's own domain, which is the domain RFC 5322 asks for and, unlike a hostname, tells the recipient nothing they did not already have.

`reply`, `forward` and `draft send` report the same shape. When a step after delivery fails, such as filing the copy in Sent or removing a sent draft, the result gains a `warnings` array describing each one. The status stays `sent` and the exit code stays 0, because the message did go out and retrying would send it twice. In table mode those warnings go to stderr, leaving stdout clean.

#### `reply` — Reply to a message

```
bifrost reply [--folder FOLDER] [--all] [--from ADDR] [--no-quote] [--no-save | --draft]
              [--body TEXT | --body-file PATH] [--body-html TEXT | --body-html-file PATH] <uid>
```

Automatically sets `In-Reply-To`/`References`. Quotes the original by default (`quoteReplies`). `--all` replies to all recipients, never addressing the same person twice or copying your own account. Addresses that differ only in a plus tag (`support+billing@`, `support+shipping@`) are different recipients and both are kept; a tagged form of your own address is still you. On a message you sent yourself, `--all` goes to the people it went to.

Replies go to the original's `Reply-To` when it has one, falling back to `From`. That is what puts a reply to a mailing list back on the list rather than in the poster's personal mailbox.

Use `--draft` to save the reply in Drafts without sending or connecting to SMTP.
It uses the same recipients, quoting and `In-Reply-To`/`References` headers as
an immediate reply, including the original's existing reference chain. The
result is `{"status": "saved", "uid": 44}` in JSON mode. `--draft` and
`--no-save` cannot be combined.

```bash
bifrost --json reply --draft --body-file reply.txt 42
# Edit the returned draft UID, then send it when ready:
bifrost draft send 44
```


#### `forward` — Forward a message

```
bifrost forward --to ADDR [--to ADDR...] [--folder FOLDER] [--from ADDR] [--no-save]
                [--body TEXT | --body-file PATH] [--body-html TEXT | --body-html-file PATH]
                [--attach PATH...] <uid>
```

Original attachments are included automatically; `--attach` appends more.

#### `delete` / `archive` / `move` / `mark-read` / `mark-unread` / `flag` / `unflag`

```
bifrost delete       [--folder FOLDER] [--permanent] <uid> [uid...]
bifrost archive      [--folder FOLDER] <uid> [uid...]
bifrost move --to FOLDER [--folder FOLDER | --from FOLDER] <uid> [uid...]
bifrost mark-read    [--folder FOLDER] <uid> [uid...]
bifrost mark-unread  [--folder FOLDER] <uid> [uid...]
bifrost flag         [--folder FOLDER] <uid> [uid...]
bifrost unflag       [--folder FOLDER] <uid> [uid...]
```

All are batch operations. JSON output reports `uids` acted on and `skippedUids` for any that didn't exist:

```json
{"status": "deleted", "uids": [42, 43], "skippedUids": [99999]}
```

`delete` moves messages to Trash, where they can be recovered until the trash is emptied. `--permanent` expunges them instead, which cannot be undone. Deleting from Trash itself expunges, since there is nowhere further to move to. The JSON result reports `permanent` and, when the messages were moved, `movedTo`.

A move that the server refuses, to a folder that is missing or full for instance, leaves the messages where they were. On a server without the MOVE extension Bifrost copies first and removes the originals only once the copy has succeeded. Removing single messages needs UID EXPUNGE (the UIDPLUS extension, or IMAP4rev2); a server with neither that nor MOVE cannot move or permanently delete safely, and `delete`, `archive` and `move` stop with the `UNSUPPORTED` error code before changing anything.

`archive` moves messages to whichever folder the server advertises as `\Archive`, so it follows a renamed or localized archive folder. If the server advertises none, it falls back to a folder named `Archive` or `Archives`, creating `Archive` if neither exists.

`flag` sets `\Flagged`, the star every mail client shows, and `unflag` clears it. Since `search --flagged` already filters on it, the pair gives you a to-do marker that survives between invocations and is visible in any other client:

```bash
bifrost flag 42                        # park it for later
bifrost --json search --flagged        # what is still parked
bifrost unflag 42                      # done with it
```

Clearing a flag that was never set is not an error, which is what IMAP does.

#### `folder` — Manage folders

```
bifrost folder list
bifrost folder status [name]
bifrost folder create <name>
bifrost folder rename <old> <new>
bifrost folder delete <name>
```

Semantic errors: `ALREADY_EXISTS` on duplicate create, `NOT_FOUND` on rename/delete/status of a missing folder.

`folder status` answers "how many are in here, and how many are unread" without selecting the mailbox or fetching a single envelope. It defaults to `INBOX`:

```bash
bifrost --json folder status | jq .unseen
```

```json
{"name": "INBOX", "total": 137, "unseen": 4, "uidNext": 1421, "uidValidity": 1}
```

`total` and `unseen` are omitted rather than reported as `0` if the server declines to give them, since not answering is not the same as answering none. Table output prints `unknown` in that case.

#### `accounts` — List configured accounts

```
bifrost accounts
```

JSON output: `[{"address": "...", "displayName": "...", "default": true, "imapHost": "...", "smtpHost": "..."}]`.

#### `draft` — Manage drafts

```
bifrost draft save [--to ADDR...] [--cc ADDR...] [--bcc ADDR...] [--subject TEXT]
                   [--from ADDR] [--approval] [--body TEXT | --body-file PATH]
                   [--body-html TEXT | --body-html-file PATH] [--attach PATH...]
bifrost draft update [same options as save] <uid>
bifrost draft list [--limit N] [--offset N]
bifrost draft send [--force] [--no-save] <uid>
bifrost draft approve <uid>
bifrost draft delete [--permanent] <uid>
```

`save` returns the draft's UID. A server without UIDPLUS does not report it, so there the draft is looked up again by its Message-ID; if that finds nothing either, `uid` is `null` and a `warnings` entry says so. It is never `0`. `--approval` tags the draft with the `$PendingApproval` IMAP keyword, and then reads the draft's flags back to make sure the server kept it. Some servers accept the message and leave the keyword out. On one of those `save` and `update` fail with the `KEYWORD_NOT_STORED` error code and remove the unmarked draft again, so that a draft reported as `pending_approval` is one that really is held back. `update` leaves the draft it was revising in place.

**Revising a draft.** `update` takes the same options as `save` plus the UID of the draft to replace:

```bash
uid=$(bifrost --json draft save --to bob@example.com --subject "Q3" --body "Rough" | jq -r .uid)
uid=$(bifrost --json draft update --to bob@example.com --subject "Q3" --body "Polished" "$uid" | jq -r .uid)
```

IMAP cannot alter a stored message, so this appends the revision and deletes what it replaced. The draft therefore gets a **new UID**, which the result reports alongside the old one as `{"status": "updated", "uid": 44, "previousUid": 43}`. Loop on the returned UID, as above, rather than reusing the original. If the revision cannot be identified (`uid` is `null`), the draft it was meant to replace is left in place and a warning says so.

The replacement content is wholesale: what you do not pass is not carried over from the old draft. The original `In-Reply-To` and `References` headers are preserved so editing a reply draft keeps it in its conversation. A draft awaiting approval stays that way, so a revision cannot walk out of the queue the original was put in.

If the revision saves but the old draft cannot be removed, you get both, reported in `warnings` with the status still `updated`. Retrying would append a third copy, so it is not treated as a failure.

**The approval workflow.** A draft saved with `--approval` will not be sent. `draft send` refuses it with the `PENDING_APPROVAL` error code and exit 1, and says so without sending anything:

```bash
uid=$(bifrost --json draft save --approval --to boss@example.com \
        --subject "Q3 numbers" --body "..." | jq -r .uid)

bifrost --json search --folder Drafts --keyword '$PendingApproval'   # what is waiting
bifrost --json draft approve "$uid"                                  # a human decides
bifrost --json draft send "$uid"                                     # now it goes
```

`draft approve` clears the keyword and nothing else. `draft send --force` sends without clearing it, for when the approval is not wanted rather than not given.

**What approval is and is not.** `$PendingApproval` is a workflow marker, not a security boundary. It makes "this is waiting for someone to look at it" visible to every mail client and keeps a draft from going out by accident or by routine. It does not stop a caller that means to send: whoever can run `draft save` can also run `draft approve`, `draft send --force`, or plain `send` with the same text, and so can an agent that has been talked into it by the mail it is reading. Where a person's approval has to be something an agent cannot give itself, the agent must not hold credentials that can send: give it an account or a tool set that can only save drafts, and let the person approve and send from another client.

`draft send` honours the `saveToSent` default and `--no-save`, the same as `send`, `reply` and `forward`.

`draft delete` moves the draft to Trash, matching `delete`; `--permanent` expunges it. A draft removed by `draft send` is expunged either way, since it has been delivered and the copy in Sent, if you kept one, is the record.

#### `config` — Configuration management

```
bifrost config init [--config PATH]
```

Creates a template config. Fails if one already exists, rather than writing over an account setup.

It writes where the rest of Bifrost reads: `--config` if given, otherwise `BIFROST_CONFIG`, otherwise `~/.bifrost/config.json`.

### Body input

The `send`, `reply`, `forward`, and `draft save` commands accept a body via three sources, in order of precedence:

| Source | How | Notes |
|--------|-----|-------|
| `--body TEXT` | Inline text | `--body ""` sends an empty body; `--body -` reads from stdin |
| `--body-file PATH` | Read from file | |
| Stdin pipe | `echo "text" \| bifrost send ...` | Used automatically when stdin is not a terminal |

Precedence: `--body` > `--body-file` > stdin. If none is available and stdin is a terminal, the command returns a usage error (it never hangs waiting for input).

#### HTML bodies

The same four commands take `--body-html TEXT` or `--body-html-file PATH`. Neither reads stdin: a pipe cannot say which of the two bodies it meant, so stdin always belongs to the plain-text one.

Supplying HTML produces a `multipart/alternative` message carrying both versions. The plain-text half is whatever `--body` said; when `--body` is absent it is derived from the markup, so a client that will not render HTML still shows the message rather than an empty one:

```bash
bifrost send --to bob@example.com --subject "Q3" \
  --body-html-file report.html                    # text alternative derived

bifrost send --to bob@example.com --subject "Q3" \
  --body "Revenue is up 12%." \
  --body-html-file report.html                    # text alternative as written
```

Deriving is a fallback rather than a conversion: it resolves entities, breaks a line where the markup does, and drops `<script>`, `<style>` and `<head>` content, which is prose in no reader. Write the text half yourself when the wording matters.

On `reply` and `forward` the quoted original is added to both halves, the HTML one as a `<blockquote>`. An answer given only as `--body-html` is derived into the plain-text half as well, ahead of the quote, so a reader without HTML gets the answer and not just the message being answered. The original is quoted as text in both: its own plain-text version, or the text of its HTML when it has no other. None of its markup is passed on, so a reply does not carry somebody else's remote pictures, forms or scripts out under your name.

### Multi-account

Accounts are resolved by `--account`, trying each reading in turn and stopping at the first that matches anything:

1. The address as written (case-insensitive): `--account you@example.com`
2. The address with plus tags ignored: `--account you+work@example.com` → `you@example.com`
3. Partial match (substring): `--account alice` → `alice@example.com`

A reading that fits more than one account is an error listing them, never a pick of whichever comes first in the file. Two accounts that differ only in their tag, `team+one@` and `team+two@`, are each selected by their full address, and `team@` on its own is ambiguous.

Without `--account`, the account marked `"default": true` is used, falling back to the first account.

## Library

The engine is importable on its own:

```go
import "github.com/lgforsberg/bifrost/mail"
```

See [`mail/README.md`](mail/README.md) for the full API reference. Minimal example:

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

	envelopes, _ := client.ListEnvelopes(ctx, "INBOX", 10, 0)
	msg, _ := client.FetchMessage(ctx, "INBOX", envelopes[0].UID, true)

	opts := mail.BuildReply(account, msg, "Thanks!", false, true)
	res, err := mail.Send(ctx, account, client, opts, true, logger)
	if err != nil {
		panic(err)
	}
	// The message is delivered by this point. Anything in res.Warnings is a
	// follow-up step that failed, such as filing the copy in Sent.
	for _, w := range res.Warnings {
		logger.Warn(w)
	}
}
```

## Project layout

```
bifrost/
├── cmd/bifrost/     CLI entrypoint (package main)
├── mail/            public IMAP/SMTP/MIME library (package mail)
└── internal/        CLI internals (commands, config, helpers, output)
```

## Dependencies

Bifrost builds on the `emersion` mail libraries (`go-imap`, `go-smtp`,
`go-message`, `go-sasl`), plus `google/uuid` and `golang.org/x/term`. Nothing
else, and no C dependencies.

Note that `go-imap/v2` is pinned at a **beta** release. It is the only
maintained IMAP v2 client for Go and the API has been stable in practice, but
the version is deliberate rather than incidental: expect churn if you vendor
it. Track moving off the beta in
[#1](https://github.com/lgforsberg/bifrost/issues/1) once upstream tags a
stable v2.

## Development

```bash
make build     # build ./bin/bifrost
make test      # run tests
make fmt       # gofmt -w
make vet       # go vet
make install   # go install ./cmd/bifrost
```

## Documentation

| Doc | Purpose |
|-----|---------|
| [`docs/ARCHITECTURE.md`](docs/ARCHITECTURE.md) | How the code fits together, request lifecycle, design decisions |
| [`CONTRIBUTING.md`](CONTRIBUTING.md) | Dev workflow and step-by-step recipes for adding commands and library methods |
| [`AGENTS.md`](AGENTS.md) | Fast orientation and the invariants to preserve (for humans and AI agents) |
| [`mail/README.md`](mail/README.md) | Full `mail` library API reference |
| [`CHANGELOG.md`](CHANGELOG.md) | Release history |
| [`SECURITY.md`](SECURITY.md) | What counts as a vulnerability, and how to report one privately |
| [GitHub Issues](https://github.com/lgforsberg/bifrost/issues) | Open work |

## Scripting examples

```bash
# Process unread messages
unread=$(bifrost --json search --unread --limit 10)
bifrost --json reply --body "Thanks, I'll handle this." 42
bifrost --json archive 42

# Compose with a piped body
echo "Weekly report attached." | bifrost --json send --to team@example.com --subject "Weekly Report"

# Draft workflow
result=$(bifrost --json draft save --to boss@example.com --subject "Proposal" --body "Draft.")
uid=$(echo "$result" | jq -r '.uid')
bifrost --json draft send "$uid"
```

## License

MIT — see [LICENSE](LICENSE).
