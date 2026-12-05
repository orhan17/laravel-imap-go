# IMAP for Laravel Go

A port of [webklex/laravel-imap](https://github.com/Webklex/laravel-imap), and of [webklex/php-imap](https://github.com/Webklex/php-imap) under it, to [Laravel Go](https://laravel.com/go): read mailboxes over IMAP, on [emersion/go-imap](https://github.com/emersion/go-imap) v2.

- Named accounts from the environment, with SSL, STARTTLS or plain connections, and passwords or OAuth (XOAUTH2, for Gmail and Microsoft 365)
- Folders: list them flat or as a tree, find, create, rename, delete, subscribe, count and append
- A query builder for messages: unseen, flagged, since, before, from, subject, text and more, with `Not`, `Or`, limits, pages, order, chunks and a Laravel paginator
- Messages with headers, text and HTML bodies decoded to UTF-8 from any charset, and attachments you save to a storage disk
- Flags, moving, copying, deleting and restoring, each with an event
- An `imap:idle` command that waits for new messages with IMAP IDLE, dispatches `MessageNew` for each, and reconnects when the connection breaks

> **Status:** early release (`v0.x`). The API may change before `v1.0.0`; breaking changes will be listed in the release notes.

## Installation

```shell
go get github.com/orhan17/laravel-imap-go
```

List the package in `bootstrap/app.go`:

```go
import imap "github.com/orhan17/laravel-imap-go"

Packages: []laravel.Package{imap.New()},
```

Set the default account in `.env`:

```ini
IMAP_HOST=imap.gmail.com
IMAP_PORT=993
IMAP_ENCRYPTION=ssl
IMAP_USERNAME=taylor@example.com
IMAP_PASSWORD=app-password
```

## Usage

`imap.From(r).Account(name)` returns a client for an account, or for the default account when the name is empty. The client connects on its first command, so disconnect it when you're done:

```go
func Inbox(r *web.Request) *web.Response {
	client, err := imap.From(r).Account("")
	if err != nil {
		return web.Fail(err)
	}
	defer client.Disconnect()

	messages, err := client.Query("INBOX").Unseen().OrderDesc().Limit(20, 1).Get(r)
	if err != nil {
		return web.Fail(err)
	}

	return web.View("inbox", messages)
}
```

Each call to `Account` returns a client of its own, so two requests never share a connection or the folder it has open. A client is safe to use from several goroutines, which take turns. When its connection breaks, the next command connects again, and a read, such as a search or a fetch, that fails on a connection kept from before runs once more on a new one. The context limits a command and is never kept by the connection: when it ends, the command stops and the next one reconnects.

To reach an account that isn't in the configuration, such as one a user typed in, use `imap.From(r).Make(imap.Account{...})`. Outside a Laravel application, `imap.NewClient(account)` returns a client that dispatches no events. Either way the server's certificate is checked unless the account sets `SkipCertValidation`, which you should set only for a server with a self-signed certificate you trust.

`Disconnect` waits for the server's answer to LOGOUT no longer than the account's `Timeout`, then closes the connection anyway.

### Folders

```go
folders, err := client.Folders(ctx)    // every folder, sorted by path
roots, err := client.FolderTree(ctx)   // top folders, with Children
inbox, err := client.Folder(ctx, "INBOX")
archive, err := client.Folder(ctx, "Archive") // by path, or else by name, such as INBOX/Archive

folder, err := client.CreateFolder(ctx, "INBOX/Invoices")
err = folder.Rename(ctx, "Archive/Invoices")
err = folder.Delete(ctx)

status, err := inbox.Status(ctx) // Messages, Unseen, UIDNext, UIDValidity
uid, err := inbox.Append(ctx, raw, []string{"Seen"}, time.Now())
err = inbox.Expunge(ctx)
```

A missing folder gives an error that matches `imap.ErrFolderNotFound`. Names outside ASCII, such as `INBOX/Отчёты`, work as they are.

### Queries

`client.Query(path)` and `folder.Query()` start a query. Each criterion narrows it:

```go
messages, err := inbox.Query().
	Unseen().
	Since(time.Now().AddDate(0, 0, -7)).
	From("billing@stripe.com").
	Subject("Invoice").
	Not(func(q *imap.Query) { q.Flagged() }).
	Limit(10, 1).
	Get(ctx)
```

| Method | Matches |
| --- | --- |
| `All` | Every message, as no criteria do |
| `Seen`, `Unseen`, `Flagged`, `Unflagged`, `Answered`, `Unanswered`, `Deleted`, `Undeleted`, `Draft` | Messages with or without the flag |
| `Keyword(k)`, `Unkeyword(k)` | Messages with or without a keyword, such as `$Important` |
| `Since(t)`, `Before(t)`, `On(t)` | Messages the server received from, before, or on `t`'s day |
| `From`, `To`, `Cc`, `Bcc`, `Subject` | Messages whose header contains the text |
| `Body(s)`, `Text(s)` | Messages whose body, or header and body, contains the text |
| `Header(name, value)` | Messages whose header contains `value`, or has the header when `value` is empty |
| `MessageID(id)`, `InReplyTo(id)` | A message by its Message-ID, or the answers to it |
| `IsXSpam`, `NoXSpam` | Messages a spam filter flagged or passed in `X-Spam-Flag` |
| `Larger(n)`, `Smaller(n)` | Messages above or below `n` bytes |
| `UID(uids...)`, `AfterUID(uid)` | Messages by UID, or the ones after a UID you saw last |
| `Not(build)`, `Or(a, b)` | Messages the criteria don't match, or that either set matches |
| `When(cond, build)`, `Unless(cond, build)` | The criteria `build` adds, depending on `cond` |

Then choose what to fetch and how:

| Method | Does |
| --- | --- |
| `Limit(limit, page)` | Returns `limit` messages from `page`, which starts at 1 |
| `OrderAsc`, `OrderDesc` | Returns the oldest or the newest messages first |
| `LeaveUnread`, `MarkAsRead` | Fetches without marking the messages as seen, as by default, or marks them |
| `FetchBody(false)` | Fetches only headers, which is faster for a list of subjects |

And run it:

```go
messages, err := q.Get(ctx)                  // the messages
count, err := q.Count(ctx)                   // how many match
uids, err := q.Search(ctx)                   // their UIDs, in the query's order
message, err := q.Find(ctx, uid)             // one message, or imap.ErrMessageNotFound
err = q.Chunked(ctx, 50, func(messages []*imap.Message) error { ... })
page, err := q.Paginate(r, r.Page(15))       // a *pagination.Paginator[*imap.Message]
```

One message that can't be read, such as one with a broken header, doesn't stop the others. `Get`, `Chunked` and `Paginate` return the messages they read and a `*imap.MessageErrors` with the UIDs and reasons of the ones they couldn't, which matches `imap.ErrUnreadable`:

```go
messages, err := q.Get(ctx)
if err != nil && !errors.Is(err, imap.ErrUnreadable) {
	return err
}
```

### Messages

A `*imap.Message` has its `UID`, `Folder`, `Subject`, `Date`, `From`, `To`, `Cc`, `Bcc`, `ReplyTo`, `Sender`, `MessageID`, `InReplyTo`, `References`, `Flags`, `InternalDate`, `Size`, the `Text` and `HTML` bodies, its `Attachments`, every header in `Headers`, and the message as the server sent it in `Raw`. Headers and bodies are decoded to UTF-8 from their charset, such as Windows-1251, KOI8-R, ISO-2022-JP or Latin-1, including headers in 8 bits without encoded words. `Header(name)` decodes any other header:

```go
for _, m := range messages {
	fmt.Println(m.From[0].Email, m.Subject, m.Header("X-Mailer"))
}

err = m.SetFlag(ctx, "Flagged")       // or `\Flagged`, or a keyword
err = m.UnsetFlag(ctx, "Seen")
err = m.MarkAsRead(ctx)
moved, err := m.Move(ctx, "Archive")  // the message in Archive, with its new UID
copied, err := m.Copy(ctx, "Backup")
err = m.Delete(ctx, true)             // flag as deleted, and expunge it
err = m.Restore(ctx)                  // remove the \Deleted flag
err = m.Save(ctx, "mail/42.eml")      // the raw message, to the default disk
```

On a server without `MOVE`, `Move` copies the message and only after the copy succeeded flags the original as deleted and expunges it with `UID EXPUNGE`. A server that has neither `MOVE` nor `UIDPLUS` can only expunge every deleted message of the folder at once, so there the original stays flagged `\Deleted` until you call `folder.Expunge(ctx)`, and `Delete(ctx, true)` returns `imap.ErrNoUIDPlus` without changing anything. `Restore` returns `imap.ErrMessageNotFound` for a message that is gone.

`imap.ParseMessage(raw)` reads an `.eml` file without a server.

### Attachments

Each `*imap.Attachment` has its `Name`, `ContentType`, `Disposition`, `ContentID` (for inline images an HTML body shows with `cid:`), `Size` and `Content`. `Save` writes it to a directory on the application's default disk, and `SaveTo` on another:

```go
for _, a := range m.Attachments {
	path, err := a.SaveTo(ctx, storage.Use("s3"), "invoices/"+strconv.Itoa(int(m.UID)))
}
```

Both save the file under its `SafeName`: the sender chooses the name, and a name such as `../../.env` becomes `env`, while a part without a name gets `attachment-N` with an extension from its type. `SaveAs(ctx, disk, path)` saves it at a path of your choosing. `MimeType` detects the type from the content, which the sender can't choose, and `Extension` returns the file's extension.

### Events

| Event | Dispatched |
| --- | --- |
| `MessageNew` | For each message that arrives while a folder idles |
| `MessageMoved`, `MessageCopied` | After `Move` and `Copy`, with the message before and after |
| `MessageDeleted`, `MessageRestored` | After `Delete` and `Restore` |
| `FlagNew`, `FlagDeleted` | After `SetFlag` and `UnsetFlag`, with the flags |
| `FolderNew`, `FolderMoved`, `FolderDeleted` | After `CreateFolder`, `Rename` and `Delete` |

Listen to them with `laravel.Listen`. The events marshal to JSON, so listeners may be queued: a message or a folder a queued listener receives has no connection, and `Move`, `SetFlag`, `Status`, `Query` and the others reach its account by name through the listener's context, on one connection per account that the worker keeps for all its jobs. `Raw` and the attachments' `Content` aren't queued, so a payload stays small: a queued listener that needs them fetches the message again with `Query(m.Folder).Find(ctx, m.UID)`.

The change on the server is done when a listener runs, so a listener's error is reported rather than returned. Only clients that `Account` and `Make` return dispatch events.

### Waiting for new messages

`imap:idle` waits for new messages in a folder with IMAP IDLE and dispatches `MessageNew` for each:

```shell
laravel imap:idle
laravel imap:idle --account=support --folder=INBOX/Tickets
laravel imap:idle --max-messages=1000
```

Run it under a process manager, such as Supervisor, as you run `queue:work`. `--max-messages` stops it after that many messages, so the process manager starts it afresh; when several arrive together it handles the whole batch first, which may go a little past the limit, since a new process starts after the newest message and would never see the rest. For the same reason, messages that arrive while the command isn't running aren't dispatched when it starts again. Ctrl+C or `SIGTERM` stops it once it handled the messages it fetched. Subjects in its output are quoted, so a subject can't inject terminal escapes or fake log lines.

When the connection breaks, the command reconnects, waiting longer after each failed attempt, up to a minute, and then fetches the messages that arrived meanwhile. It reports each failure, and each message it can't read, and goes on. It fails at once only when it can't connect when it starts, so a wrong host or password shows in your logs right away. A dropped notification costs at most five minutes: it checks for messages itself that often.

To handle messages in your own code, call `Idle` on a folder:

```go
err := inbox.Idle(ctx, func(ctx context.Context, m *imap.Message) error {
	return m.MarkAsRead(ctx)
})
```

`Idle` uses a connection of its own, returns when `ctx` ends, and stops when the function returns an error. The function's context isn't canceled when `ctx` ends, so the message at hand is finished.

### OAuth

Set `IMAP_AUTHENTICATION=oauth` and the access token in `IMAP_PASSWORD`. Access tokens expire within hours, so for a long-running `imap:idle`, give the account a `Token` function that returns a fresh one each time the client connects:

```go
imap.New(func(cfg *imap.Config) {
	acc := cfg.Accounts["default"]
	acc.Token = func(ctx context.Context) (string, error) {
		token, err := googleTokens.Token() // an oauth2.TokenSource
		if err != nil {
			return "", err
		}
		return token.AccessToken, nil
	}
	cfg.Accounts["default"] = acc
})
```

### Secrets

Passwords and tokens never show in errors or logs: `fmt` and `slog` print an `Account` with its password as `[redacted]`, JSON leaves it out, and errors hide it even from a server that echoes a failed login.

## Testing

The package's tests run against a real IMAP server in the test's process, go-imap's `imapserver` with its memory backend, on real Laravel Go applications. Your tests can do the same:

```go
backend := imapmemserver.New()
user := imapmemserver.NewUser("taylor@example.com", "secret")
user.Create("INBOX", nil)
backend.AddUser(user)

server := imapserver.New(&imapserver.Options{
	NewSession:   func(*imapserver.Conn) (imapserver.Session, *imapserver.GreetingData, error) { return backend.NewSession(), nil, nil },
	Caps:         goimap.CapSet{goimap.CapIMAP4rev1: {}, goimap.CapIMAP4rev2: {}},
	InsecureAuth: true,
})
ln, _ := net.Listen("tcp", "127.0.0.1:0")
go server.Serve(ln)

client := laraveltest.New(t, bootstrap.Options(), laraveltest.Env(map[string]string{
	"IMAP_HOST":       "127.0.0.1",
	"IMAP_PORT":       strconv.Itoa(ln.Addr().(*net.TCPAddr).Port),
	"IMAP_ENCRYPTION": "notls",
	"IMAP_USERNAME":   "taylor@example.com",
	"IMAP_PASSWORD":   "secret",
}))
```

Store messages with `user.Append`, and assert events with `eventtest.New(client)`.

Run the package's own tests with `go test ./...`.

## Configuration

The default account reads these variables:

| Variable | Default | Description |
| --- | --- | --- |
| `IMAP_HOST` | `localhost` | The server's host |
| `IMAP_PORT` | `993` | The server's port |
| `IMAP_ENCRYPTION` | `ssl` | `ssl` or `tls` for TLS from the start, `starttls`, or `notls` (also `false`) for none |
| `IMAP_VALIDATE_CERT` | `true` | Checks the server's certificate; `false` sets `SkipCertValidation` |
| `IMAP_USERNAME` | | The name to log in with |
| `IMAP_PASSWORD` | | The password, or the OAuth access token |
| `IMAP_AUTHENTICATION` | | `oauth` for XOAUTH2, or empty for a password |
| `IMAP_TIMEOUT` | `30` | Seconds to connect and log in |
| `IMAP_DEFAULT_ACCOUNT` | `default` | The account `Account("")` returns |
| `IMAP_ACCOUNTS` | | More accounts, separated by commas |

Each account in `IMAP_ACCOUNTS` reads the same variables with its name after `IMAP_`, in capitals and with `_` for other characters, and takes the default account's value for each one it doesn't set, as the PHP package merges them. An account on a host of its own doesn't take the default account's username and password, so a forgotten variable can't send them to another server:

```ini
IMAP_ACCOUNTS=support,billing
IMAP_SUPPORT_HOST=imap.gmail.com
IMAP_SUPPORT_USERNAME=support@example.com
IMAP_SUPPORT_PASSWORD=...
IMAP_BILLING_USERNAME=billing@example.com
```

A value that doesn't parse, such as `IMAP_ENCRYPTION=ssl3`, stops the application from starting.

`imap.New` takes functions that change the `imap.Config` read from these variables:

| Field | Default | Description |
| --- | --- | --- |
| `Default` | `default` | The default account's name |
| `Accounts` | the default account | The accounts by name, each an `imap.Account` |
| `Order` | `imap.Ascending` | The order queries return messages in |
| `MarkAsRead` | `false` | Queries mark the messages they fetch as seen |
| `FetchBody` | `true` | Queries fetch bodies and attachments, not only headers |

An `imap.Account` also takes a `Token` function for OAuth and a `TLSConfig`, such as one with a certificate authority of your own.

## Differences from the Laravel package

- **Configuration** comes from environment variables and the functions passed to `imap.New`, as Laravel Go has no config files to publish. Named accounts are listed in `IMAP_ACCOUNTS`.
- **Clients:** `Account` returns a new client each time, where the PHP facade keeps one per account, so concurrent requests don't share a connection. A client reconnects by itself after its connection breaks.
- **One bad message** never stops a query, as with the PHP package's `soft_fail` always on: the query returns the other messages and a `*MessageErrors`.
- **Idle** reconnects after a broken connection and fetches what arrived meanwhile, where the PHP command exits. The command takes `--account`, `--folder` and `--max-messages` where the PHP one is a class to extend, and checks for messages itself every five minutes, as the PHP package's idle timeout does.
- **Events** carry the message or folder, and a listener's error is reported, not thrown, as the change on the server is done. Queued listeners reach the message's account again by its name.
- **Attachments** are saved to a storage disk under a safe name, never under the name the sender chose as it is.
- **Addresses** have `Name` and `Email`, rather than `personal`, `mailbox`, `host` and `full`.
- **A date that can't be read** is the zero time, as with `fallback_date` unset.
- **Messages** are found by UID only: sequence numbers change as messages come and go. Queries return slices in order rather than collections keyed by `message_key`.
- **OAuth** takes a `Token` function for fresh tokens, which the PHP package doesn't have.
- **Not ported:**
  - POP3, NNTP and the legacy protocol on PHP's imap extension, as go-imap speaks IMAP only.
  - The `proxy` settings.
  - The `debug` option, as the raw traffic holds the password.
  - `whereNew`, `whereOld` and `whereRecent`, as IMAP4rev2 dropped `\Recent` and go-imap can't search for it.
  - `whereLanguage`: use `Header("Content-Language", code)`.
  - Masks, as Go has no `__call`: write functions that take a `*Message`.
  - The `decoding` options and custom decoders: decoding is built in.
  - `Message::thread`, `getStructure` and the `Part` objects, `Folder::overview`, `Client::getQuota` and `Client::Id`.
  - The trash path and `force_move` of `Message::delete`: use `Move(ctx, "Trash")`.
  - `fetch_flags` and the `flags` list: flags are always fetched, and any flag is accepted.
  - Extensions such as Gmail's `X-GM-LABELS`.

## Contributing

Contributions are welcome, from bug reports to the features of the Laravel package that aren't ported yet. If you use the package and miss something, open an issue or send a pull request. [CONTRIBUTING.md](CONTRIBUTING.md) explains how to run the checks.

## License

MIT. See [LICENSE.md](LICENSE.md).
