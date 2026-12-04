package imap_test

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/eventtest"
	"go.laravel.com/laraveltest"

	imap "github.com/orhan17/laravel-imap-go"
)

// idler runs Folder.Idle in the background and collects what it hands over.
type idler struct {
	messages chan *imap.Message
	done     chan error
	cancel   context.CancelFunc
}

func startIdle(t *testing.T, ctx context.Context, f *imap.Folder, handle func(m *imap.Message) error) *idler {
	t.Helper()

	ctx, cancel := context.WithCancel(ctx)
	i := &idler{messages: make(chan *imap.Message, 10), done: make(chan error, 1), cancel: cancel}
	go func() {
		i.done <- f.Idle(ctx, func(ctx context.Context, m *imap.Message) error {
			if ctx.Err() != nil {
				t.Error("the handler's context is canceled")
			}
			i.messages <- m
			if handle != nil {
				return handle(m)
			}
			return nil
		})
	}()
	t.Cleanup(func() {
		cancel()
		<-i.done
	})

	return i
}

func (i *idler) next(t *testing.T) *imap.Message {
	t.Helper()

	select {
	case m := <-i.messages:
		return m
	case err := <-i.done:
		t.Fatalf("Idle returned %v before a message arrived", err)
	case <-time.After(10 * time.Second):
		t.Fatal("no message arrived")
	}

	return nil
}

func (i *idler) stop(t *testing.T) error {
	t.Helper()

	i.cancel()
	select {
	case err := <-i.done:
		i.done <- err
		return err
	case <-time.After(10 * time.Second):
		t.Fatal("Idle didn't return after its context ended")
	}

	return nil
}

func TestIdleHandsOverNewMessagesAndDispatchesEvents(t *testing.T) {
	s := startServer(t)
	s.seed("INBOX", plain("old@example.com", "Already here", "x"))
	client := newApp(t, s)
	events := eventtest.New(client)
	c := account(t, client)
	inbox, err := c.Folder(client.Context(), "INBOX")
	if err != nil {
		t.Fatal(err)
	}

	i := startIdle(t, client.Context(), inbox, nil)
	s.waitIdle()
	s.seed("INBOX", gmailAlternative)
	m := i.next(t)
	if m.Subject != "Re: Café meeting ☕" || m.UID != 2 || m.Account != "default" || !strings.Contains(m.Text, "café") {
		t.Errorf("the first new message = %q, UID %d, account %q", m.Subject, m.UID, m.Account)
	}

	s.waitIdle()
	s.seed("INBOX", plain("a@example.com", "Second", "2"), plain("b@example.com", "Third", "3"))
	if got := []string{i.next(t).Subject, i.next(t).Subject}; got[0] != "Second" || got[1] != "Third" {
		t.Errorf("the next messages = %v", got)
	}

	if err := i.stop(t); err != nil {
		t.Errorf("Idle() = %v after its context ended, want nil", err)
	}
	events.AssertDispatchedTimes[imap.MessageNew](3)
	events.AssertDispatched(func(e imap.MessageNew) bool { return e.Message.Subject == "Third" && e.Message.Folder == "INBOX" })
	events.AssertNotDispatched(func(e imap.MessageNew) bool { return e.Message.Subject == "Already here" })

	// The messages change through the folder's client, not the idle one.
	if err := m.MarkAsRead(client.Context()); err != nil {
		t.Fatal(err)
	}
	if n, _ := c.Query("INBOX").Seen().Count(client.Context()); n != 1 {
		t.Error("MarkAsRead() on an idled message didn't reach the server")
	}
}

func TestAMessageChangesWhileIdleIdlesAgain(t *testing.T) {
	s := startServer(t)
	c := imap.NewClient(s.account())
	defer c.Disconnect()
	inbox, err := c.Folder(t.Context(), "INBOX")
	if err != nil {
		t.Fatal(err)
	}

	i := startIdle(t, t.Context(), inbox, nil)
	s.waitIdle()
	s.seed("INBOX", plain("a@example.com", "Flag me later", "1"))
	m := i.next(t)
	s.waitIdle()

	done := make(chan error, 1)
	go func() { done <- m.SetFlag(t.Context(), "Flagged") }()
	select {
	case err := <-done:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("SetFlag() waits for the idling connection")
	}
}

func TestIdleReconnectsAndCatchesUp(t *testing.T) {
	s := startServer(t)
	client := newApp(t, s)
	c := account(t, client)
	inbox, err := c.Folder(client.Context(), "INBOX")
	if err != nil {
		t.Fatal(err)
	}

	i := startIdle(t, client.Context(), inbox, nil)
	s.waitIdle()
	s.seed("INBOX", plain("a@example.com", "Before the break", "1"))
	if m := i.next(t); m.Subject != "Before the break" {
		t.Fatalf("got %q", m.Subject)
	}
	s.waitIdle()

	s.dropConnections()
	// It arrives while Idle waits to reconnect, and Idle fetches it after.
	s.seed("INBOX", plain("b@example.com", "During the break", "2"))
	if m := i.next(t); m.Subject != "During the break" {
		t.Errorf("after reconnecting, got %q", m.Subject)
	}
	s.waitIdle()
	s.seed("INBOX", plain("c@example.com", "After the break", "3"))
	if m := i.next(t); m.Subject != "After the break" {
		t.Errorf("then got %q", m.Subject)
	}
	if err := i.stop(t); err != nil {
		t.Errorf("Idle() = %v", err)
	}
	client.AssertReported(imap.ErrConnectionLost)
}

func TestIdleStartsOverWhenTheFolderIsRecreated(t *testing.T) {
	s := startServer(t)
	s.seed("Archive", plain("a@example.com", "One", "1"), plain("b@example.com", "Two", "2"))
	client := newApp(t, s)
	archive, err := account(t, client).Folder(client.Context(), "Archive")
	if err != nil {
		t.Fatal(err)
	}

	i := startIdle(t, client.Context(), archive, nil)
	s.waitIdle()
	s.dropConnections()
	if err := s.user.Delete("Archive"); err != nil {
		t.Fatal(err)
	}
	if err := s.user.Create("Archive", nil); err != nil {
		t.Fatal(err)
	}
	s.waitIdle()
	// The new folder's UIDs start at 1, below the old folder's next UID.
	s.seed("Archive", plain("c@example.com", "Fresh", "3"))
	if m := i.next(t); m.Subject != "Fresh" || m.UID != 1 {
		t.Errorf("got %q with UID %d", m.Subject, m.UID)
	}
}

func TestIdleSkipsAMessageItCantRead(t *testing.T) {
	s := startServer(t)
	var mu sync.Mutex
	unreadable := 0
	client := newApp(t, s, laraveltest.OptionFunc(func(_ testing.TB, options *laravel.Options) {
		options.Errors.Report = func(_ context.Context, err error) {
			if errors.Is(err, imap.ErrUnreadable) {
				mu.Lock()
				unreadable++
				mu.Unlock()
			}
		}
	}))
	inbox, err := account(t, client).Folder(client.Context(), "INBOX")
	if err != nil {
		t.Fatal(err)
	}

	i := startIdle(t, client.Context(), inbox, nil)
	s.waitIdle()
	s.seed("INBOX", broken)
	s.waitIdle()
	s.seed("INBOX", plain("a@example.com", "Readable", "1"))
	if m := i.next(t); m.Subject != "Readable" {
		t.Errorf("got %q", m.Subject)
	}
	s.waitIdle()
	s.seed("INBOX", plain("b@example.com", "Readable too", "2"))
	if m := i.next(t); m.Subject != "Readable too" {
		t.Errorf("got %q", m.Subject)
	}

	// The broken message is reported once, not on each fetch after it.
	mu.Lock()
	defer mu.Unlock()
	if unreadable != 1 {
		t.Errorf("the broken message was reported %d times, want once", unreadable)
	}
}

func TestIdleStopsWhenTheHandlerFails(t *testing.T) {
	s := startServer(t)
	c := imap.NewClient(s.account())
	defer c.Disconnect()
	inbox, err := c.Folder(t.Context(), "INBOX")
	if err != nil {
		t.Fatal(err)
	}

	stop := errors.New("stop")
	i := startIdle(t, t.Context(), inbox, func(*imap.Message) error { return stop })
	s.waitIdle()
	s.seed("INBOX", plain("a@example.com", "One", "1"), plain("b@example.com", "Two", "2"))
	i.next(t)
	select {
	case err := <-i.done:
		i.done <- err
		if !errors.Is(err, stop) {
			t.Errorf("Idle() = %v, want the handler's error", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Idle didn't stop")
	}
	if len(i.messages) != 0 {
		t.Error("Idle handed over a message after the handler failed")
	}
}

func TestIdleFailsAtOnceForAWrongSetting(t *testing.T) {
	s := startServer(t)
	c := imap.NewClient(s.account())
	defer c.Disconnect()
	inbox, err := c.Folder(t.Context(), "INBOX")
	if err != nil {
		t.Fatal(err)
	}

	if err := inbox.Idle(t.Context(), nil); err == nil {
		t.Error("Idle() without a handler succeeded")
	}
	handle := func(context.Context, *imap.Message) error { return nil }
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := inbox.Idle(ctx, handle); err != nil {
		t.Errorf("Idle() with an ended context = %v, want nil", err)
	}

	gone, err := c.CreateFolder(t.Context(), "Gone")
	if err != nil {
		t.Fatal(err)
	}
	if err := gone.Delete(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := gone.Idle(t.Context(), handle); !errors.Is(err, imap.ErrFolderNotFound) {
		t.Errorf("Idle() in a deleted folder = %v", err)
	}

	// The folder's client logs in, and Idle's connection then can't.
	acc := s.account()
	acc.Authentication, acc.Password = imap.OAuth, ""
	calls := 0
	acc.Token = func(context.Context) (string, error) {
		calls++
		if calls > 1 {
			return "", errors.New("the refresh token was revoked")
		}
		return token, nil
	}
	oauth := imap.NewClient(acc)
	defer oauth.Disconnect()
	inbox, err = oauth.Folder(t.Context(), "INBOX")
	if err != nil {
		t.Fatal(err)
	}
	if err := inbox.Idle(t.Context(), handle); err == nil || !strings.Contains(err.Error(), "the refresh token was revoked") {
		t.Errorf("Idle() when it can't log in = %v", err)
	}
}

// fakeServer is a scripted server for what the memory backend can't do. It
// lists INBOX, accepts any login, and advertises IDLE when idle is true.
func fakeServer(t *testing.T, idle bool) net.Listener {
	t.Helper()

	caps := "IMAP4rev1 AUTH=PLAIN"
	if idle {
		caps += " IDLE"
	}

	idles := 0

	return scriptedServer(t, func(tag, cmd, line string) string {
		switch cmd {
		case "CAPABILITY":
			return "* CAPABILITY " + caps + "\r\n" + tag + " OK done"
		case "LIST":
			return "* LIST () \"/\" INBOX\r\n" + tag + " OK done"
		case "SELECT":
			return "* 2 EXISTS\r\n* OK [UIDVALIDITY 1] ok\r\n" + tag + " OK [READ-WRITE] done"
		case "UID":
			if strings.Contains(line, "SEARCH") {
				return "* SEARCH 5 7\r\n" + tag + " OK done"
			}
			body := "Subject: Old\r\n\r\nold\r\n"
			return fmt.Sprintf("* 2 FETCH (UID 7 FLAGS () RFC822.SIZE %d BODY[] {%d}\r\n%s)\r\n%s OK done", len(body), len(body), body, tag)
		case "IDLE":
			idles++
			if idles == 1 {
				// Wakes the client at once.
				return "+ idling\r\n* 3 EXISTS"
			}
			return "+ idling"
		}

		return tag + " OK done"
	})
}

func TestIdleNeedsAServerWithIDLE(t *testing.T) {
	ln := fakeServer(t, false)
	c := imap.NewClient(imap.Account{Host: "127.0.0.1", Port: ln.Addr().(*net.TCPAddr).Port, Encryption: imap.NoTLS, Username: username, Password: password})
	defer c.Disconnect()
	inbox, err := c.Folder(t.Context(), "INBOX")
	if err != nil {
		t.Fatal(err)
	}

	err = inbox.Idle(t.Context(), func(context.Context, *imap.Message) error { return nil })
	if !errors.Is(err, imap.ErrIdleNotSupported) {
		t.Errorf("Idle() = %v, want ErrIdleNotSupported", err)
	}
}

func TestIdleFindsTheNextUIDWithoutUIDNEXT(t *testing.T) {
	// The fake server's SELECT has no UIDNEXT and its messages have the
	// UIDs 5 and 7, so Idle starts after 7, and hands over nothing when it
	// wakes and the server still has only those.
	ln := fakeServer(t, true)
	c := imap.NewClient(imap.Account{Host: "127.0.0.1", Port: ln.Addr().(*net.TCPAddr).Port, Encryption: imap.NoTLS, Username: username, Password: password})
	defer c.Disconnect()
	inbox, err := c.Folder(t.Context(), "INBOX")
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	err = inbox.Idle(ctx, func(_ context.Context, m *imap.Message) error {
		t.Errorf("Idle handed over the old message %d", m.UID)
		return nil
	})
	if err != nil {
		t.Errorf("Idle() = %v", err)
	}
}

func TestTheIdleCommand(t *testing.T) {
	s := startServer(t)
	s.seed("INBOX", plain("old@example.com", "Already here", "x"))
	client := newApp(t, s)
	events := eventtest.New(client)

	done := make(chan *laraveltest.CommandResult, 1)
	go func() { done <- client.Command("imap:idle --max-messages=2") }()
	s.waitIdle()
	s.seed("INBOX", plain("a@example.com", "First", "1"))
	s.waitIdle()
	s.seed("INBOX", plain("b@example.com", "Second", "2"), plain("c@example.com", "Third", "3"))

	var result *laraveltest.CommandResult
	select {
	case result = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("imap:idle didn't stop after --max-messages")
	}
	result.AssertSuccessful().
		AssertErrorOutputContains("Waiting for new messages in INBOX.").
		AssertErrorOutputContains("New message received: First").
		AssertErrorOutputContains("New message received: Second").
		AssertErrorOutputMissing("Third").
		AssertErrorOutputMissing("Already here").
		AssertErrorOutputContains("Stopped after 2 new messages.")
	events.AssertDispatchedTimes[imap.MessageNew](2)
	events.AssertDispatched(func(e imap.MessageNew) bool { return e.Message.Subject == "Second" && e.Message.Account == "default" })
}

func TestTheIdleCommandStopsOnASignal(t *testing.T) {
	s := startServer(t)
	client := newApp(t, s, laraveltest.Env(map[string]string{"IMAP_ACCOUNTS": "support", "IMAP_SUPPORT_USERNAME": username}))

	client.Command("imap:idle --account=support --folder=Projects", laraveltest.Signal(os.Interrupt)).
		AssertSuccessful().
		AssertErrorOutputContains("Waiting for new messages in INBOX/Projects.").
		AssertErrorOutputContains("Stopped after 0 new messages.")
}

func TestTheIdleCommandFails(t *testing.T) {
	s := startServer(t)
	client := newApp(t, s)

	client.Command("imap:idle --account=sales").AssertFailed().AssertErrorOutputContains(`no account has this name: "sales"`)
	client.Command("imap:idle --folder=Spam").AssertFailed().AssertErrorOutputContains(`the folder doesn't exist: "Spam"`)

	wrong := newApp(t, s, laraveltest.Env(map[string]string{"IMAP_PASSWORD": "wrong-password"}))
	wrong.Command("imap:idle").AssertFailed().AssertErrorOutputContains("logging in").AssertErrorOutputMissing("wrong-password")
}
