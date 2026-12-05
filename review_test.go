package imap_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"go.laravel.com/laraveltest"

	imap "github.com/orhan17/laravel-imap-go"
)

func plainMessage(subject string) string {
	return "From: a@example.com\nTo: t@example.com\nSubject: " + subject + "\nDate: Fri, 20 Nov 2026 10:00:00 +0000\nMessage-ID: <" + subject + "@x>\n\nbody\n"
}

func TestAnAccountBuiltInCodeChecksTheCertificate(t *testing.T) {
	s := startServer(t, func(o *serverOptions) { o.implicitTLS = true })
	acc := imap.Account{Host: s.host, Port: s.port, Username: username, Password: password, Timeout: 5 * time.Second}

	if err := imap.NewClient(acc).Connect(t.Context()); err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Errorf("Connect() to an untrusted certificate = %v, want a certificate error", err)
	}

	acc.SkipCertValidation = true
	c := imap.NewClient(acc)
	defer c.Disconnect()
	if err := c.Connect(t.Context()); err != nil {
		t.Errorf("Connect() with SkipCertValidation = %v", err)
	}
}

func TestAFailedMoveWithoutMOVEKeepsTheMessage(t *testing.T) {
	s := startServer(t, func(o *serverOptions) { o.rev1Only = true })
	uids := s.seed("INBOX", plainMessage("Keep me"))
	client := newApp(t, s)
	c := account(t, client)
	ctx := client.Context()

	m, err := c.Query("INBOX").Find(ctx, uids[0])
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Move(ctx, "Archiv"); err == nil {
		t.Error("Move() to a missing folder succeeded")
	}
	if got, err := c.Query("INBOX").Find(ctx, uids[0]); err != nil || got.HasFlag(`\Deleted`) {
		t.Errorf("after the failed move the message is gone or deleted: %v, %v", got, err)
	}
}

func TestAMoveWithoutMOVEOrUIDPLUSLeavesTheOtherDeletedMessages(t *testing.T) {
	s := startServer(t, func(o *serverOptions) { o.rev1Only = true })
	uids := s.seed("INBOX", plainMessage("Move me"), plainMessage("Restore me later"))
	client := newApp(t, s)
	c := account(t, client)
	ctx := client.Context()

	later, _ := c.Query("INBOX").Find(ctx, uids[1])
	if err := later.Delete(ctx, false); err != nil {
		t.Fatal(err)
	}
	m, _ := c.Query("INBOX").Find(ctx, uids[0])
	if _, err := m.Move(ctx, "Archive"); err != nil {
		t.Fatal(err)
	}
	if n, err := c.Query("Archive").Count(ctx); err != nil || n != 1 {
		t.Errorf("Archive has %d messages, %v, want the moved one", n, err)
	}
	if _, err := c.Query("INBOX").Find(ctx, uids[1]); err != nil {
		t.Errorf("the other deleted message was expunged: %v", err)
	}
	if moved, err := c.Query("INBOX").Find(ctx, uids[0]); err != nil || !moved.HasFlag(`\Deleted`) {
		t.Errorf("the original should stay flagged as deleted: %v, %v", moved, err)
	}
}

func TestDeleteAndExpungeNeedsUIDPLUS(t *testing.T) {
	s := startServer(t, func(o *serverOptions) { o.rev1Only = true })
	uids := s.seed("INBOX", plainMessage("One"), plainMessage("Two"))
	client := newApp(t, s)
	c := account(t, client)
	ctx := client.Context()

	two, _ := c.Query("INBOX").Find(ctx, uids[1])
	if err := two.Delete(ctx, false); err != nil {
		t.Fatal(err)
	}
	one, _ := c.Query("INBOX").Find(ctx, uids[0])
	if err := one.Delete(ctx, true); !errors.Is(err, imap.ErrNoUIDPlus) {
		t.Errorf("Delete(true) without UIDPLUS = %v, want ErrNoUIDPlus", err)
	}
	if err := two.Restore(ctx); err != nil {
		t.Errorf("Restore() = %v", err)
	}
	if got, err := c.Query("INBOX").Find(ctx, uids[1]); err != nil || got.HasFlag(`\Deleted`) {
		t.Errorf("the restored message: %v, %v", got, err)
	}
}

func TestRestoringAMessageThatIsGoneFails(t *testing.T) {
	s := startServer(t)
	uids := s.seed("INBOX", plainMessage("One"))
	client := newApp(t, s)
	c := account(t, client)
	ctx := client.Context()

	m, _ := c.Query("INBOX").Find(ctx, uids[0])
	if err := m.Delete(ctx, true); err != nil {
		t.Fatal(err)
	}
	if err := m.Restore(ctx); !errors.Is(err, imap.ErrMessageNotFound) {
		t.Errorf("Restore() of an expunged message = %v, want ErrMessageNotFound", err)
	}
}

func TestQueuedMessagesShareOneConnectionPerAccount(t *testing.T) {
	s := startServer(t)
	uids := s.seed("INBOX", plainMessage("One"))
	client := newApp(t, s)
	ctx := client.Context()
	c := account(t, client)
	m, _ := c.Query("INBOX").Find(ctx, uids[0])
	payload, _ := json.Marshal(imap.FlagNew{Message: m})

	before, goroutines := s.connections(), runtime.NumGoroutine()
	for range 10 {
		var ev imap.FlagNew
		if err := json.Unmarshal(payload, &ev); err != nil {
			t.Fatal(err)
		}
		if err := ev.Message.SetFlag(ctx, "Flagged"); err != nil {
			t.Fatal(err)
		}
	}
	if n := s.connections() - before; n > 1 {
		t.Errorf("10 queued messages opened %d connections, want at most 1", n)
	}
	if n := runtime.NumGoroutine() - goroutines; n > 5 {
		t.Errorf("%d more goroutines after 10 queued messages", n)
	}
}

func TestAQueuedFolderReachesItsAccount(t *testing.T) {
	s := startServer(t)
	s.seed("INBOX", plainMessage("One"))
	client := newApp(t, s)
	ctx := client.Context()
	c := account(t, client)
	f, err := c.Folder(ctx, "INBOX")
	if err != nil {
		t.Fatal(err)
	}
	payload, _ := json.Marshal(imap.FolderNew{Folder: f})
	var ev imap.FolderNew
	if err := json.Unmarshal(payload, &ev); err != nil {
		t.Fatal(err)
	}

	// Query first: Status keeps the client it finds on the folder.
	if n, err := ev.Folder.Query().Count(ctx); err != nil || n != 1 {
		t.Errorf("Query().Count() = %d, %v", n, err)
	}
	if status, err := ev.Folder.Status(ctx); err != nil || status.Messages != 1 {
		t.Errorf("Status() = %+v, %v", status, err)
	}

	detached := imap.Folder{Path: "INBOX"}
	if _, err := detached.Status(t.Context()); !errors.Is(err, imap.ErrDetached) {
		t.Errorf("Status() of a folder without an account = %v, want ErrDetached", err)
	}
	if _, err := detached.Query().Count(t.Context()); !errors.Is(err, imap.ErrDetached) {
		t.Errorf("Query() of a folder without an account = %v, want ErrDetached", err)
	}
}

func TestIdleFinishesTheBatchWhenTheHandlerStops(t *testing.T) {
	s := startServer(t)
	client := newApp(t, s)
	ctx := client.Context()
	c := account(t, client)
	inbox, _ := c.Folder(ctx, "INBOX")

	var handled atomic.Int32
	done := make(chan error, 1)
	stop := errors.New("enough")
	go func() {
		done <- inbox.Idle(ctx, func(ctx context.Context, m *imap.Message) error {
			handled.Add(1)
			return stop
		})
	}()
	s.waitIdle()
	s.dropConnections()
	s.seed("INBOX", plainMessage("A"), plainMessage("B"), plainMessage("C"))
	select {
	case err := <-done:
		if !errors.Is(err, stop) {
			t.Errorf("Idle() = %v, want the handler's error", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Idle didn't return")
	}
	if n := handled.Load(); n != 3 {
		t.Errorf("handled %d of the 3 messages fetched together", n)
	}
}

func TestDisconnectGivesUpOnAServerThatDoesntAnswer(t *testing.T) {
	ln := scriptedServer(t, func(tag, cmd, _ string) string {
		switch cmd {
		case "CAPABILITY":
			return "* CAPABILITY IMAP4rev1\r\n" + tag + " OK done"
		case "LOGIN", "LIST":
			return tag + " OK done"
		}
		return "" // never answers LOGOUT
	})
	acc := imap.Account{Host: "127.0.0.1", Port: port(ln), Encryption: imap.NoTLS, Username: username, Password: password, Timeout: 500 * time.Millisecond}
	c := imap.NewClient(acc)
	if _, err := c.Folders(t.Context()); err != nil {
		t.Fatal(err)
	}

	done := make(chan struct{})
	go func() {
		c.Disconnect()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("Disconnect() still blocked 3 s after a 500 ms timeout")
	}
	if c.IsConnected() {
		t.Error("the client is still connected")
	}
}

func TestQueuedEventsLeaveAttachmentContentOut(t *testing.T) {
	raw := "From: a@example.com\r\nSubject: x\r\nMIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=b\r\n\r\n--b\r\nContent-Type: text/plain\r\n\r\nhi\r\n--b\r\nContent-Type: application/pdf; name=a.pdf\r\nContent-Disposition: attachment; filename=a.pdf\r\nContent-Transfer-Encoding: base64\r\n\r\n" + base64.StdEncoding.EncodeToString([]byte(strings.Repeat("secret-pdf-bytes", 100))) + "\r\n--b--\r\n"
	m, err := imap.ParseMessage([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(imap.MessageNew{Message: m})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(payload), base64.StdEncoding.EncodeToString([]byte("secret-pdf-bytes"))[:12]) {
		t.Errorf("the attachment's content is queued: %d bytes", len(payload))
	}
	if !strings.Contains(string(payload), `"a.pdf"`) {
		t.Errorf("the attachment's name is missing: %s", payload)
	}
}

func TestAnEscapedPasswordIsRedacted(t *testing.T) {
	pw := `pa"ss\word`
	ln := scriptedServer(t, func(tag, cmd, line string) string {
		switch cmd {
		case "LOGIN":
			return tag + " NO [AUTHENTICATIONFAILED] Unknown command: " + line
		case "CAPABILITY":
			return "* CAPABILITY IMAP4rev1\r\n" + tag + " OK done"
		}
		return tag + " OK done"
	})
	acc := imap.Account{Host: "127.0.0.1", Port: port(ln), Encryption: imap.NoTLS, Username: username, Password: pw}
	err := imap.NewClient(acc).Connect(t.Context())
	if err == nil || strings.Contains(err.Error(), `pa\"ss\\word`) || strings.Contains(err.Error(), pw) {
		t.Errorf("Connect() = %v, want the password redacted", err)
	}
}

func TestObsoleteZoneAbbreviationsKeepTheirOffsets(t *testing.T) {
	for zone, offset := range map[string]int{"PST": -8, "PDT": -7, "EST": -5, "EDT": -4, "CST": -6, "CDT": -5, "MST": -7, "MDT": -6, "UT": 0, "GMT": 0} {
		m, err := imap.ParseMessage([]byte("From: a@example.com\r\nDate: Tue, 1 Mar 2022 10:00:00 " + zone + "\r\nSubject: s\r\n\r\nb\r\n"))
		if err != nil {
			t.Fatal(err)
		}
		want := time.Date(2022, 3, 1, 10-offset, 0, 0, 0, time.UTC)
		if !m.Date.Equal(want) {
			t.Errorf("%s: Date = %v, want %v", zone, m.Date, want.UTC())
		}
	}

	m, err := imap.ParseMessage([]byte("From: a@example.com\r\nDate: Tue, 1 Mar 2022 10:00:00 CET\r\nSubject: s\r\n\r\nb\r\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !m.Date.IsZero() {
		t.Errorf("an unknown zone gives %v, want the zero time rather than a guess", m.Date)
	}
}

func TestSafeNameDropsFormatCharacters(t *testing.T) {
	a := &imap.Attachment{Name: "invoice\u202efdp.exe", ContentType: "application/pdf"}
	if got := a.SafeName(); strings.ContainsRune(got, '\u202e') {
		t.Errorf("SafeName() = %q, want the bidi override dropped", got)
	}
}

func TestAfterUIDInsideNotAndOr(t *testing.T) {
	s := startServer(t)
	s.seed("INBOX", plainMessage("One"), plainMessage("Two"), plainMessage("Three"))
	client := newApp(t, s)
	ctx := client.Context()
	c := account(t, client)

	uids, err := c.Query("INBOX").Not(func(q *imap.Query) { q.AfterUID(10) }).Search(ctx)
	if err != nil || len(uids) != 3 {
		t.Errorf("Not(AfterUID(10)) = %v, %v, want all 3", uids, err)
	}
	uids, err = c.Query("INBOX").Or(func(q *imap.Query) { q.AfterUID(10) }, func(q *imap.Query) { q.Subject("nothing matches") }).Search(ctx)
	if err != nil || len(uids) != 0 {
		t.Errorf("Or(AfterUID(10), nothing) = %v, %v, want none", uids, err)
	}
	uids, err = c.Query("INBOX").AfterUID(1).Search(ctx)
	if err != nil || len(uids) != 2 {
		t.Errorf("AfterUID(1) = %v, %v, want 2", uids, err)
	}
}

func TestANamedAccountOnItsOwnHostDoesntTakeTheDefaultPassword(t *testing.T) {
	s := startServer(t)
	env := s.env()
	env["IMAP_ACCOUNTS"] = "support,billing"
	env["IMAP_SUPPORT_HOST"] = "imap.elsewhere.test"
	env["IMAP_BILLING_USERNAME"] = "billing@example.com"
	client := newApp(t, s, laraveltest.Env(env))

	cfg := imap.From(client.Context()).Config()
	if got := cfg.Accounts["support"]; got.Username != "" || got.Password != "" {
		t.Errorf("support on its own host took the default credentials: %q", got.Username)
	}
	if got := cfg.Accounts["billing"]; got.Password != password {
		t.Error("billing on the default host should take the default password")
	}
}
