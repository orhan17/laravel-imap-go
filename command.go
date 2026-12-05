package imap

import (
	"context"
	"errors"
	"flag"
	"os"

	"go.laravel.com/console"
)

// IdleCommand is imap:idle, which waits for new messages in a folder and
// dispatches MessageNew for each, until it's stopped. Run it under a process
// manager, such as Supervisor, as you run queue:work.
type IdleCommand struct {
	imap *IMAP

	account     string
	folder      string
	maxMessages int
}

func (*IdleCommand) Name() string { return "imap:idle" }

func (*IdleCommand) Description() string {
	return "Fetch new messages by utilising IMAP IDLE"
}

// LongRunning keeps the command out of a trace that would never end.
func (*IdleCommand) LongRunning() bool { return true }

// Signals lets the command finish the message at hand before it stops.
func (*IdleCommand) Signals() []os.Signal { return console.ShutdownSignals() }

func (i *IdleCommand) Flags(flags *flag.FlagSet) {
	flags.StringVar(&i.account, "account", "", "The `account` to idle on, the default account unless set")
	flags.StringVar(&i.folder, "folder", "INBOX", "The `folder` to watch")
	flags.IntVar(&i.maxMessages, "max-messages", 0, "Stop after this many new `messages`, so a process manager starts it afresh; 0 for no limit")
}

// errEnough stops Idle once the command handled --max-messages.
var errEnough = errors.New("enough messages")

func (i *IdleCommand) Run(ctx context.Context, c *console.Console) error {
	client, err := i.imap.Account(i.account)
	if err != nil {
		return err
	}
	defer client.Disconnect()
	folder, err := client.Folder(ctx, i.folder)
	if err != nil {
		return err
	}

	ctx, stop := context.WithCancel(ctx)
	defer stop()
	go func() {
		select {
		case <-c.Signals:
			stop()
		case <-ctx.Done():
		}
	}()

	c.Infof("Waiting for new messages in %s.", folder.Path)
	handled := 0
	err = folder.Idle(ctx, func(_ context.Context, m *Message) error {
		c.Infof("New message received: %q", m.Subject)
		handled++
		if i.maxMessages > 0 && handled >= i.maxMessages {
			return errEnough
		}

		return nil
	})
	if err != nil && !errors.Is(err, errEnough) {
		return err
	}
	c.Infof("Stopped after %d new messages.", handled)

	return nil
}
