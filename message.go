package imap

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	goimap "github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	"go.laravel.com/storage"
)

// Message is a message of a folder, with its headers decoded to UTF-8. It
// marshals to JSON, so events that carry it can be queued, without Raw.
type Message struct {
	// Account is the name of the account the message came from.
	Account string `json:"account"`
	// Folder is the path of the folder the message is in.
	Folder string `json:"folder"`
	// UID is the message's unique ID in the folder.
	UID uint32 `json:"uid"`

	MessageID  string    `json:"message_id"`
	Subject    string    `json:"subject"`
	Date       time.Time `json:"date"`
	From       []Address `json:"from"`
	Sender     []Address `json:"sender"`
	ReplyTo    []Address `json:"reply_to"`
	To         []Address `json:"to"`
	Cc         []Address `json:"cc"`
	Bcc        []Address `json:"bcc"`
	InReplyTo  []string  `json:"in_reply_to"`
	References []string  `json:"references"`
	// Headers are every header as the message has it, not decoded, by
	// their canonical names, such as "X-Mailer". Header decodes one.
	Headers map[string][]string `json:"headers"`

	// Text is the plain text body, decoded to UTF-8.
	Text string `json:"text"`
	// HTML is the HTML body, decoded to UTF-8.
	HTML string `json:"html"`
	// Attachments are the message's files, inline images included.
	Attachments []*Attachment `json:"attachments"`

	// Flags are the message's flags, such as \Seen and \Flagged.
	Flags []string `json:"flags"`
	// InternalDate is when the server received the message.
	InternalDate time.Time `json:"internal_date"`
	// Size is the size of the whole message in bytes.
	Size int64 `json:"size"`

	// Raw is the message as the server sent it: the whole message, or only
	// its header when the query didn't fetch bodies.
	Raw []byte `json:"-"`

	client *Client
}

// Address is a sender or a recipient.
type Address struct {
	// Name is the display name, such as "Taylor Otwell".
	Name string `json:"name"`
	// Email is the address, such as "taylor@laravel.com".
	Email string `json:"email"`
}

// String returns the address as a header has it, such as
// `"Taylor Otwell" <taylor@laravel.com>`.
func (a Address) String() string {
	if a.Name == "" {
		return a.Email
	}
	if a.Email == "" {
		return a.Name
	}

	return fmt.Sprintf("%q <%s>", a.Name, a.Email)
}

// Header returns the first value of the header with name, decoded to UTF-8,
// or "".
func (m *Message) Header(name string) string {
	values := m.Headers[canonicalKey(name)]
	if len(values) == 0 {
		return ""
	}

	return decodeWords(values[0], m.charset())
}

// charset is the message's top level charset, for headers in 8 bits.
func (m *Message) charset() string {
	values := m.Headers["Content-Type"]
	if len(values) == 0 {
		return ""
	}

	return contentTypeCharset(values[0])
}

// HasTextBody reports whether the message has a plain text body.
func (m *Message) HasTextBody() bool { return m.Text != "" }

// HasHTMLBody reports whether the message has an HTML body.
func (m *Message) HasHTMLBody() bool { return m.HTML != "" }

// HasAttachments reports whether the message has attachments.
func (m *Message) HasAttachments() bool { return len(m.Attachments) > 0 }

// HasFlag reports whether the message has flag, such as "Seen" or "\Seen".
func (m *Message) HasFlag(flag string) bool {
	want := normalizeFlag(flag)

	return slices.ContainsFunc(m.Flags, func(f string) bool { return strings.EqualFold(f, want) })
}

// IsSeen reports whether the message has the \Seen flag.
func (m *Message) IsSeen() bool { return m.HasFlag("Seen") }

// systemFlags are IMAP's flags, which start with a backslash.
var systemFlags = []string{`\Seen`, `\Answered`, `\Flagged`, `\Deleted`, `\Draft`, `\Recent`}

// normalizeFlag returns the IMAP name of flag: "seen" and "\seen" become
// "\Seen", and a keyword stays as it is.
func normalizeFlag(flag string) string {
	flag = strings.TrimSpace(flag)
	bare := strings.TrimPrefix(flag, `\`)
	for _, f := range systemFlags {
		if strings.EqualFold(f[1:], bare) {
			return f
		}
	}

	return flag
}

func toFlags(flags []string) []goimap.Flag {
	var out []goimap.Flag
	for _, f := range flags {
		if f = normalizeFlag(f); f != "" {
			out = append(out, goimap.Flag(f))
		}
	}

	return out
}

// ErrDetached is the error for a change to a message that the package can't
// find on the server: one without a folder or a UID, such as one that
// ParseMessage returned or a copy whose UID the server didn't tell, or one
// without a client or an account to reach one with.
var ErrDetached = errors.New("imap: the message can't be found on the server: fetch it with a query first")

// conn returns the client of the message. A message that a queued listener
// received has none, so it reaches its account through ctx's application.
func (m *Message) conn(ctx context.Context) (*Client, error) {
	if m.UID == 0 || m.Folder == "" {
		return nil, ErrDetached
	}
	if m.client != nil {
		return m.client, nil
	}
	c, err := sharedClient(ctx, m.Account)
	if err != nil {
		return nil, err
	}
	m.client = c

	return c, nil
}

// sharedClient returns the shared client of the account with name, for a
// message or a folder that a queued listener received.
func sharedClient(ctx context.Context, name string) (*Client, error) {
	if name == "" || !inApp(ctx) {
		return nil, ErrDetached
	}

	return From(ctx).sharedClient(name)
}

// SetFlag adds flags, such as "Seen" or "Flagged", to the message, and
// dispatches FlagNew.
func (m *Message) SetFlag(ctx context.Context, flags ...string) error {
	return m.store(ctx, goimap.StoreFlagsAdd, flags)
}

// UnsetFlag removes flags from the message, and dispatches FlagDeleted.
func (m *Message) UnsetFlag(ctx context.Context, flags ...string) error {
	return m.store(ctx, goimap.StoreFlagsDel, flags)
}

func (m *Message) store(ctx context.Context, op goimap.StoreFlagsOp, flags []string) error {
	imapFlags := toFlags(flags)
	if len(imapFlags) == 0 {
		return nil
	}
	c, err := m.conn(ctx)
	if err != nil {
		return err
	}
	err = c.run(ctx, m.Folder, false, func(conn *imapclient.Client) error {
		return conn.Store(goimap.UIDSetNum(goimap.UID(m.UID)), &goimap.StoreFlags{Op: op, Silent: true, Flags: imapFlags}, nil).Close()
	})
	if err != nil {
		return fmt.Errorf("imap: changing the flags of the message %d in %q: %w", m.UID, m.Folder, err)
	}

	names := make([]string, len(imapFlags))
	for i, f := range imapFlags {
		names[i] = string(f)
	}
	if op == goimap.StoreFlagsAdd {
		for _, f := range names {
			if !m.HasFlag(f) {
				m.Flags = append(m.Flags, f)
			}
		}
		c.dispatch(ctx, FlagNew{Message: m, Flags: names})
	} else {
		m.Flags = slices.DeleteFunc(m.Flags, func(f string) bool {
			return slices.ContainsFunc(names, func(n string) bool { return strings.EqualFold(n, f) })
		})
		c.dispatch(ctx, FlagDeleted{Message: m, Flags: names})
	}

	return nil
}

// MarkAsRead sets the \Seen flag.
func (m *Message) MarkAsRead(ctx context.Context) error { return m.SetFlag(ctx, `\Seen`) }

// MarkAsUnread removes the \Seen flag.
func (m *Message) MarkAsUnread(ctx context.Context) error { return m.UnsetFlag(ctx, `\Seen`) }

// Copy copies the message to the folder with path and returns the copy,
// whose UID is 0 when the server doesn't tell it (without UIDPLUS). It
// dispatches MessageCopied.
func (m *Message) Copy(ctx context.Context, path string) (*Message, error) {
	c, err := m.conn(ctx)
	if err != nil {
		return nil, err
	}
	var data *goimap.CopyData
	err = c.run(ctx, m.Folder, false, func(conn *imapclient.Client) error {
		data, err = conn.Copy(goimap.UIDSetNum(goimap.UID(m.UID)), path).Wait()
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("imap: copying the message %d from %q to %q: %w", m.UID, m.Folder, path, err)
	}
	var dest goimap.NumSet
	if data != nil {
		dest = data.DestUIDs
	}
	copied := m.movedTo(path, dest)
	c.dispatch(ctx, MessageCopied{Message: m, Copy: copied})

	return copied, nil
}

// Move moves the message to the folder with path and returns it there,
// with a UID of 0 when the server doesn't tell it (without UIDPLUS). It
// dispatches MessageMoved.
//
// A server without MOVE gets COPY, and only when the copy succeeded, a
// STORE of \Deleted and a UID EXPUNGE of this message. A server that has
// neither MOVE nor UIDPLUS can only expunge every deleted message of the
// folder at once, so the original stays in the folder, flagged \Deleted,
// until Folder.Expunge.
func (m *Message) Move(ctx context.Context, path string) (*Message, error) {
	c, err := m.conn(ctx)
	if err != nil {
		return nil, err
	}
	var dest goimap.NumSet
	err = c.run(ctx, m.Folder, false, func(conn *imapclient.Client) error {
		uids := goimap.UIDSetNum(goimap.UID(m.UID))
		if conn.Caps().Has(goimap.CapMove) {
			data, err := conn.Move(uids, path).Wait()
			if data != nil {
				dest = data.DestUIDs
			}
			return err
		}
		// go-imap's own fallback sends COPY, STORE and EXPUNGE at once, so
		// a copy that fails still deletes the message.
		data, err := conn.Copy(uids, path).Wait()
		if err != nil {
			return err
		}
		dest = data.DestUIDs
		if err := conn.Store(uids, &goimap.StoreFlags{Op: goimap.StoreFlagsAdd, Silent: true, Flags: []goimap.Flag{goimap.FlagDeleted}}, nil).Close(); err != nil {
			return err
		}
		if !conn.Caps().Has(goimap.CapUIDPlus) {
			return nil
		}

		return conn.UIDExpunge(uids).Close()
	})
	if err != nil {
		return nil, fmt.Errorf("imap: moving the message %d from %q to %q: %w", m.UID, m.Folder, path, err)
	}
	moved := m.movedTo(path, dest)
	c.dispatch(ctx, MessageMoved{Message: m, Moved: moved})

	return moved, nil
}

// movedTo returns a copy of m in the folder with path, with its UID there
// from dest, the UIDs the server gave.
func (m *Message) movedTo(path string, dest goimap.NumSet) *Message {
	moved := *m
	moved.Folder, moved.UID = path, 0
	moved.Flags = slices.Clone(m.Flags)
	if set, ok := dest.(goimap.UIDSet); ok {
		if uids, ok := set.Nums(); ok && len(uids) == 1 {
			moved.UID = uint32(uids[0])
		}
	}

	return &moved
}

// ErrNoUIDPlus is the error for removing one message for good on a server
// without UIDPLUS, whose EXPUNGE would remove every message of the folder
// flagged as deleted.
var ErrNoUIDPlus = errors.New("imap: the server can't remove one message for good without UIDPLUS: delete it without expunging, then call Folder.Expunge to remove every deleted message of the folder")

// Delete flags the message as deleted and, when expunge is true, removes
// it for good. It dispatches MessageDeleted. On a server without UIDPLUS,
// Delete with expunge returns ErrNoUIDPlus before it changes anything.
func (m *Message) Delete(ctx context.Context, expunge bool) error {
	c, err := m.conn(ctx)
	if err != nil {
		return err
	}
	err = c.run(ctx, m.Folder, false, func(conn *imapclient.Client) error {
		uids := goimap.UIDSetNum(goimap.UID(m.UID))
		if expunge && !conn.Caps().Has(goimap.CapUIDPlus) {
			return ErrNoUIDPlus
		}
		if err := conn.Store(uids, &goimap.StoreFlags{Op: goimap.StoreFlagsAdd, Silent: true, Flags: []goimap.Flag{goimap.FlagDeleted}}, nil).Close(); err != nil {
			return err
		}
		if !expunge {
			return nil
		}

		return conn.UIDExpunge(uids).Close()
	})
	if err != nil {
		return fmt.Errorf("imap: deleting the message %d in %q: %w", m.UID, m.Folder, err)
	}
	if !m.HasFlag(`\Deleted`) {
		m.Flags = append(m.Flags, `\Deleted`)
	}
	c.dispatch(ctx, MessageDeleted{Message: m})

	return nil
}

// Restore removes the \Deleted flag of a message that wasn't expunged. It
// dispatches MessageRestored, and returns ErrMessageNotFound for a message
// that is gone.
func (m *Message) Restore(ctx context.Context) error {
	c, err := m.conn(ctx)
	if err != nil {
		return err
	}
	err = c.run(ctx, m.Folder, false, func(conn *imapclient.Client) error {
		// Without Silent, the server answers with the message's flags, so a
		// message that is gone shows up as no answer.
		answered, err := conn.Store(goimap.UIDSetNum(goimap.UID(m.UID)), &goimap.StoreFlags{Op: goimap.StoreFlagsDel, Flags: []goimap.Flag{goimap.FlagDeleted}}, nil).Collect()
		if err == nil && len(answered) == 0 {
			return ErrMessageNotFound
		}

		return err
	})
	if err != nil {
		return fmt.Errorf("imap: restoring the message %d in %q: %w", m.UID, m.Folder, err)
	}
	m.Flags = slices.DeleteFunc(m.Flags, func(f string) bool { return strings.EqualFold(f, `\Deleted`) })
	c.dispatch(ctx, MessageRestored{Message: m})

	return nil
}

// Save writes the raw message, as an .eml file, to path on the
// application's default disk.
func (m *Message) Save(ctx context.Context, path string) error {
	return m.SaveTo(ctx, storage.From(ctx), path)
}

// SaveTo writes the raw message to path on disk, such as
// storage.Use("s3").
func (m *Message) SaveTo(ctx context.Context, disk *storage.Disk, path string) error {
	if disk == nil {
		return errors.New("imap: saving a message needs a disk")
	}
	if len(m.Raw) == 0 {
		return errors.New("imap: the message has no raw content to save")
	}

	return disk.Put(ctx, path, m.Raw)
}
