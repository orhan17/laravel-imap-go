package imap

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	goimap "github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
)

// Folder is a mailbox on the server, such as INBOX.
type Folder struct {
	// Account is the name of the client's account.
	Account string `json:"account"`
	// Path is the folder's full name, such as "INBOX/Archive".
	Path string `json:"path"`
	// Name is the last part of Path, such as "Archive".
	Name string `json:"name"`
	// Delimiter separates the parts of Path, such as "/" or ".".
	Delimiter string `json:"delimiter"`
	// Attributes are the server's attributes of the folder, such as
	// \HasChildren or \Sent.
	Attributes []string `json:"attributes"`
	// Children are the folders inside this one, filled by FolderTree.
	Children []*Folder `json:"children,omitempty"`

	client *Client
}

// HasChildren reports whether the folder has folders inside it.
func (f *Folder) HasChildren() bool {
	return len(f.Children) > 0 || f.hasAttribute(goimap.MailboxAttrHasChildren)
}

// NoSelect reports whether the folder only holds other folders, so it has no
// messages of its own.
func (f *Folder) NoSelect() bool {
	return f.hasAttribute(goimap.MailboxAttrNoSelect) || f.hasAttribute(goimap.MailboxAttrNonExistent)
}

func (f *Folder) hasAttribute(attr goimap.MailboxAttr) bool {
	return slices.ContainsFunc(f.Attributes, func(a string) bool { return strings.EqualFold(a, string(attr)) })
}

// Client returns the client the folder came from, or nil for a folder that
// a queued listener received.
func (f *Folder) Client() *Client {
	return f.client
}

// conn returns the client of the folder. A folder that a queued listener
// received has none, so it reaches its account through ctx's application.
func (f *Folder) conn(ctx context.Context) (*Client, error) {
	if f.client != nil {
		return f.client, nil
	}
	if f.Path == "" {
		return nil, ErrDetached
	}
	c, err := sharedClient(ctx, f.Account)
	if err != nil {
		return nil, err
	}
	f.client = c

	return c, nil
}

func (c *Client) folder(data *goimap.ListData) *Folder {
	f := &Folder{Account: c.name, Path: data.Mailbox, Name: data.Mailbox, client: c}
	if data.Delim != 0 {
		f.Delimiter = string(data.Delim)
		f.Name = data.Mailbox[strings.LastIndex(data.Mailbox, f.Delimiter)+1:]
	}
	for _, attr := range data.Attrs {
		f.Attributes = append(f.Attributes, string(attr))
	}

	return f
}

// Folders returns every folder of the account, sorted by path.
func (c *Client) Folders(ctx context.Context) ([]*Folder, error) {
	return c.list(ctx, "*")
}

func (c *Client) list(ctx context.Context, pattern string) ([]*Folder, error) {
	var folders []*Folder
	err := c.run(ctx, "", true, func(conn *imapclient.Client) error {
		all, err := conn.List("", pattern, nil).Collect()
		if err != nil {
			return fmt.Errorf("imap: listing folders: %w", err)
		}
		folders = folders[:0]
		for _, data := range all {
			folders = append(folders, c.folder(data))
		}

		return nil
	})
	slices.SortFunc(folders, func(a, b *Folder) int { return strings.Compare(a.Path, b.Path) })

	return folders, err
}

// FolderTree returns the account's top folders, with the folders inside
// each in Children.
func (c *Client) FolderTree(ctx context.Context) ([]*Folder, error) {
	all, err := c.Folders(ctx)
	if err != nil {
		return nil, err
	}
	byPath := make(map[string]*Folder, len(all))
	for _, f := range all {
		byPath[f.Path] = f
	}
	var roots []*Folder
	for _, f := range all {
		if parent := byPath[f.parentPath()]; parent != nil && parent != f {
			parent.Children = append(parent.Children, f)
			continue
		}
		roots = append(roots, f)
	}

	return roots, nil
}

func (f *Folder) parentPath() string {
	if f.Delimiter == "" {
		return ""
	}
	i := strings.LastIndex(f.Path, f.Delimiter)
	if i < 0 {
		return ""
	}

	return f.Path[:i]
}

// Folder returns the folder with path, such as "INBOX/Archive", or, when no
// folder has that path, the first folder whose name is path, such as
// "Archive". It returns ErrFolderNotFound when neither exists.
func (c *Client) Folder(ctx context.Context, path string) (*Folder, error) {
	if path == "" {
		return nil, fmt.Errorf("%w: the path is empty", ErrFolderNotFound)
	}
	found, err := c.list(ctx, quoteWildcards(path))
	if err != nil {
		return nil, err
	}
	for _, f := range found {
		if f.Path == path || strings.EqualFold(path, "INBOX") && strings.EqualFold(f.Path, "INBOX") {
			return f, nil
		}
	}
	all, err := c.Folders(ctx)
	if err != nil {
		return nil, err
	}
	for _, f := range all {
		if f.Name == path {
			return f, nil
		}
	}

	return nil, fmt.Errorf("%w: %q", ErrFolderNotFound, path)
}

// quoteWildcards replaces * in a folder's path, a LIST wildcard that
// matches across levels, with %, which matches within one level, and
// Folder keeps only the exact path of what LIST returns.
func quoteWildcards(path string) string {
	return strings.ReplaceAll(path, "*", "%")
}

// CreateFolder creates a folder with path and returns it. It dispatches
// FolderNew.
func (c *Client) CreateFolder(ctx context.Context, path string) (*Folder, error) {
	if path == "" {
		return nil, errors.New("imap: a folder needs a path")
	}
	err := c.run(ctx, "", false, func(conn *imapclient.Client) error {
		return conn.Create(path, nil).Wait()
	})
	if err != nil {
		return nil, fmt.Errorf("imap: creating the folder %q: %w", path, err)
	}
	f, err := c.Folder(ctx, path)
	if err != nil {
		return nil, err
	}
	c.dispatch(ctx, FolderNew{Folder: f})

	return f, nil
}

// DeleteFolder deletes the folder with path and the messages in it.
func (c *Client) DeleteFolder(ctx context.Context, path string) error {
	f, err := c.Folder(ctx, path)
	if err != nil {
		return err
	}

	return f.Delete(ctx)
}

// Delete deletes the folder and the messages in it. It dispatches
// FolderDeleted.
func (f *Folder) Delete(ctx context.Context) error {
	c, err := f.conn(ctx)
	if err != nil {
		return err
	}
	err = c.run(ctx, "", false, func(conn *imapclient.Client) error {
		// Some servers refuse to delete the selected folder, so CLOSE
		// leaves it first. CLOSE also expunges it, which deleting does
		// anyway, and works on every server, unlike UNSELECT.
		if c.selected == f.Path {
			if err := conn.UnselectAndExpunge().Wait(); err != nil {
				return err
			}
			c.selected = ""
		}

		return conn.Delete(f.Path).Wait()
	})
	if err != nil {
		return fmt.Errorf("imap: deleting the folder %q: %w", f.Path, err)
	}
	c.dispatch(ctx, FolderDeleted{Folder: f})

	return nil
}

// Rename renames the folder to path, which may move it into another
// folder, and updates f. It dispatches FolderMoved.
func (f *Folder) Rename(ctx context.Context, path string) error {
	if path == "" {
		return errors.New("imap: a folder needs a path")
	}
	c, err := f.conn(ctx)
	if err != nil {
		return err
	}
	old := *f
	err = c.run(ctx, "", false, func(conn *imapclient.Client) error {
		// The server keeps the folder selected under its new name, so the
		// next command on the old path must select that path again.
		if c.selected == f.Path {
			c.selected = ""
		}

		return conn.Rename(f.Path, path, nil).Wait()
	})
	if err != nil {
		return fmt.Errorf("imap: renaming the folder %q to %q: %w", f.Path, path, err)
	}
	f.Path, f.Name = path, path
	if f.Delimiter != "" {
		f.Name = path[strings.LastIndex(path, f.Delimiter)+1:]
	}
	renamed := *f
	c.dispatch(ctx, FolderMoved{Old: &old, New: &renamed})

	return nil
}

// Subscribe adds the folder to the account's subscribed folders.
func (f *Folder) Subscribe(ctx context.Context) error {
	c, err := f.conn(ctx)
	if err != nil {
		return err
	}
	return c.run(ctx, "", false, func(conn *imapclient.Client) error {
		return conn.Subscribe(f.Path).Wait()
	})
}

// Unsubscribe removes the folder from the account's subscribed folders.
func (f *Folder) Unsubscribe(ctx context.Context) error {
	c, err := f.conn(ctx)
	if err != nil {
		return err
	}
	return c.run(ctx, "", false, func(conn *imapclient.Client) error {
		return conn.Unsubscribe(f.Path).Wait()
	})
}

// Status is what the server counts in a folder.
type Status struct {
	// Messages is how many messages the folder has.
	Messages uint32 `json:"messages"`
	// Unseen is how many of them aren't seen.
	Unseen uint32 `json:"unseen"`
	// UIDNext is the UID the next message will get.
	UIDNext uint32 `json:"uidnext"`
	// UIDValidity changes when the folder's UIDs no longer name the same
	// messages, such as after the folder was recreated.
	UIDValidity uint32 `json:"uidvalidity"`
}

// Status returns the folder's counts, without selecting it.
func (f *Folder) Status(ctx context.Context) (Status, error) {
	var status Status
	c, err := f.conn(ctx)
	if err != nil {
		return status, err
	}
	err = c.run(ctx, "", true, func(conn *imapclient.Client) error {
		data, err := conn.Status(f.Path, &goimap.StatusOptions{NumMessages: true, NumUnseen: true, UIDNext: true, UIDValidity: true}).Wait()
		if err != nil {
			return folderError(f.Path, err)
		}
		status = Status{UIDNext: uint32(data.UIDNext), UIDValidity: data.UIDValidity}
		if data.NumMessages != nil {
			status.Messages = *data.NumMessages
		}
		if data.NumUnseen != nil {
			status.Unseen = *data.NumUnseen
		}

		return nil
	})

	return status, err
}

// Append stores raw, a whole message as RFC 5322 text, in the folder, such
// as a copy of a sent message, and returns its UID when the server tells it
// (with UIDPLUS), or 0. flags, such as "Seen", set its flags, and a non-zero
// date its internal date.
func (f *Folder) Append(ctx context.Context, raw []byte, flags []string, date time.Time) (uint32, error) {
	if len(raw) == 0 {
		return 0, errors.New("imap: the message to append is empty")
	}
	var uid uint32
	c, err := f.conn(ctx)
	if err != nil {
		return 0, err
	}
	err = c.run(ctx, "", false, func(conn *imapclient.Client) error {
		cmd := conn.Append(f.Path, int64(len(raw)), &goimap.AppendOptions{Flags: toFlags(flags), Time: date})
		if _, err := bytes.NewReader(raw).WriteTo(cmd); err != nil {
			cmd.Close()
			return err
		}
		if err := cmd.Close(); err != nil {
			return err
		}
		data, err := cmd.Wait()
		if err != nil {
			return err
		}
		uid = uint32(data.UID)

		return nil
	})
	if err != nil {
		return 0, fmt.Errorf("imap: appending a message to %q: %w", f.Path, err)
	}

	return uid, nil
}

// Expunge removes the folder's messages flagged as deleted for good.
func (f *Folder) Expunge(ctx context.Context) error {
	c, err := f.conn(ctx)
	if err != nil {
		return err
	}
	return c.run(ctx, f.Path, false, func(conn *imapclient.Client) error {
		return conn.Expunge().Close()
	})
}

// Query starts a query for the folder's messages. For a folder that a
// queued listener received, the query reaches the folder's account when it
// runs.
func (f *Folder) Query() *Query {
	if f.client == nil {
		return &Query{account: f.Account, folder: f.Path, page: 1, fetchBody: true}
	}

	return f.client.Query(f.Path)
}

// Messages is Query, as the PHP package names it.
func (f *Folder) Messages() *Query {
	return f.Query()
}
