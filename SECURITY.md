# Security policy

Bifrost handles mailbox credentials, access tokens, and message content, so a
bug here can have consequences beyond a crash. Reports are welcome.

## Reporting a vulnerability

Use GitHub's private reporting:
[**Report a vulnerability**](https://github.com/lgforsberg/bifrost/security/advisories/new).
That opens a channel visible only to you and the maintainer. Please do not open
a public issue for anything exploitable.

Useful in a report: the version (`bifrost version`), what an attacker would gain,
and the smallest input or configuration that shows it. A failing test is ideal,
but prose is fine.

This is a single-maintainer project with no bounty. Expect an acknowledgement
within about a week. If a fix is warranted it ships in the next release, with a
GitHub advisory once users have had a chance to upgrade.

## Supported versions

Only the latest release receives fixes. There are no maintenance branches.

## Scope

In scope, roughly in order of how seriously they are taken:

- Credentials or tokens leaking into output, logs, or a file the user did not
  name.
- Recipients disclosed against intent, such as a `Bcc` reaching delivered
  message bytes.
- Writing outside a directory the user pointed at, for example via a
  sender-controlled attachment name.
- Message parsing that hangs, exhausts memory, or crashes on hostile input.
- TLS or authentication that fails open, or an error that misreports which of
  the two went wrong.

Out of scope: vulnerabilities in your mail provider, file permissions on a
config file you created, and anything requiring an attacker who already has
local read access to `~/.bifrost/`.
