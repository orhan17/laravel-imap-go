package imap

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	goimap "github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
)

// ErrIdleNotSupported is the error for a server without IDLE.
var ErrIdleNotSupported = errors.New("imap: the server doesn't support IDLE")

const (
	// maxBackoff is the longest Idle waits between attempts to reconnect.
	maxBackoff = time.Minute
	// idleRefresh is how long Idle idles before it checks for messages
	// itself, in case a server or a router dropped a notification, as the
	// PHP package's timeout of 300 seconds does.
	idleRefresh = 5 * time.Minute
)

// Idle waits for new messages in the folder on a connection of its own, and
// calls handle with each one as it arrives, until ctx ends. It dispatches
// MessageNew for each, when the client belongs to an application.
//
// When the connection breaks, Idle reconnects, waiting longer after each
// failed attempt, up to a minute, and then fetches the messages that arrived
// meanwhile. It reports each failure, and a message it can't read, and goes
// on. It returns an error only when it can't connect at first, so a wrong
// setting shows at once, or when handle returns one, after it handled the
// rest of the messages that arrived together. handle and the
// listeners receive a context that ctx's end doesn't cancel, so the message
// at hand is finished.
func (f *Folder) Idle(ctx context.Context, handle func(ctx context.Context, m *Message) error) error {
	if handle == nil {
		return errors.New("imap: Idle needs a function")
	}
	ctx = orBackground(ctx)
	base, err := f.conn(ctx)
	if err != nil {
		return err
	}
	arrived := make(chan struct{}, 1)
	c := &Client{name: base.name, account: base.account, options: base.options, imap: base.imap}
	c.onData = &imapclient.UnilateralDataHandler{Mailbox: func(data *imapclient.UnilateralDataMailbox) {
		if data.NumMessages != nil {
			select {
			case arrived <- struct{}{}:
			default:
			}
		}
	}}
	defer c.Disconnect()
	work := context.WithoutCancel(ctx)

	next, validity, err := c.openIdle(ctx, f.Path)
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return err
	}
	backoff := time.Second
	for {
		err := c.idleOnce(ctx, arrived)
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			c.report(work, fmt.Errorf("imap: idling in %q: %w", f.Path, err))
			for {
				select {
				case <-ctx.Done():
					return nil
				case <-time.After(backoff):
				}
				uidNext, uidValidity, err := c.openIdle(ctx, f.Path)
				if ctx.Err() != nil {
					return nil
				}
				if err == nil {
					if uidValidity != validity {
						next, validity = uidNext, uidValidity
					}
					backoff = time.Second
					break
				}
				c.report(work, fmt.Errorf("imap: reconnecting to idle in %q: %w", f.Path, err))
				backoff = min(backoff*2, maxBackoff)
			}
		}

		messages, err := c.Query(f.Path).AfterUID(next - 1).Get(work)
		if errs, ok := errors.AsType[*MessageErrors](err); ok {
			for _, failed := range *errs {
				next = max(next, failed.UID+1)
				c.report(work, failed)
			}
		} else if err != nil {
			c.report(work, err)
			continue
		}
		slices.SortFunc(messages, func(a, b *Message) int { return cmp.Compare(a.UID, b.UID) })
		// The whole batch is handled even when handle stops Idle, since a
		// new Idle starts after the newest message and would never see the
		// rest.
		var stop error
		for _, m := range messages {
			next = max(next, m.UID+1)
			// The idle connection is busy idling, so changes to the message
			// go through the folder's own client.
			m.client = base
			c.dispatch(work, MessageNew{Message: m})
			if err := handle(work, m); err != nil && stop == nil {
				stop = err
			}
		}
		if stop != nil {
			return stop
		}
	}
}

// openIdle connects, selects path, and returns the UID the next message
// will get and the folder's UIDVALIDITY.
func (c *Client) openIdle(ctx context.Context, path string) (next, validity uint32, err error) {
	err = c.run(ctx, "", false, func(conn *imapclient.Client) error {
		caps := conn.Caps()
		if !caps.Has(goimap.CapIdle) && !caps.Has(goimap.CapIMAP4rev2) {
			return ErrIdleNotSupported
		}
		data, err := conn.Select(path, nil).Wait()
		if err != nil {
			c.selected = ""
			return folderError(path, err)
		}
		c.selected = path
		next, validity = uint32(data.UIDNext), data.UIDValidity
		if next != 0 {
			return nil
		}
		// A server that doesn't send UIDNEXT: the next UID is above the
		// highest one.
		found, err := conn.UIDSearch(&goimap.SearchCriteria{}, nil).Wait()
		if err != nil {
			return err
		}
		next = 1
		for _, uid := range found.AllUIDs() {
			next = max(next, uint32(uid)+1)
		}

		return nil
	})

	return next, validity, err
}

// ErrConnectionLost is the error Idle reports for a connection that broke.
var ErrConnectionLost = errors.New("imap: the connection was lost")

// idleOnce idles until a message arrives, ctx ends, the connection breaks,
// or it's time to check for messages anyway.
func (c *Client) idleOnce(ctx context.Context, arrived <-chan struct{}) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if !c.aliveLocked() {
		c.closeLocked()
		return ErrConnectionLost
	}
	conn := c.conn
	cmd, err := conn.Idle()
	if err != nil {
		c.closeLocked()
		return err
	}
	refresh := time.NewTimer(idleRefresh)
	defer refresh.Stop()
	select {
	case <-ctx.Done():
	case <-arrived:
	case <-conn.Closed():
	case <-refresh.C:
	}
	err = errors.Join(cmd.Close(), cmd.Wait())
	if !c.aliveLocked() {
		c.closeLocked()
		return ErrConnectionLost
	}

	return err
}
