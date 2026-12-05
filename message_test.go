package imap_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"go.laravel.com/eventtest"
	"go.laravel.com/laraveltest"
	"go.laravel.com/storage"

	imap "github.com/orhan17/laravel-imap-go"
)

// fetchOne seeds raw in INBOX and returns it as a query fetches it.
func fetchOne(t *testing.T, raw string) *imap.Message {
	t.Helper()

	s := startServer(t)
	s.seed("INBOX", raw)
	c := imap.NewClient(s.account())
	t.Cleanup(func() { c.Disconnect() })
	got, err := c.Query("INBOX").Get(t.Context())
	if err != nil || len(got) != 1 {
		t.Fatalf("Get() = %v, %v", got, err)
	}

	return got[0]
}

func TestAMultipartAlternativeMessage(t *testing.T) {
	m := fetchOne(t, gmailAlternative)

	if m.Subject != "Re: Café meeting ☕" {
		t.Errorf("Subject = %q", m.Subject)
	}
	if want := []imap.Address{{Name: "José García", Email: "jose@gmail.com"}}; !reflect.DeepEqual(m.From, want) {
		t.Errorf("From = %+v", m.From)
	}
	if want := []imap.Address{{Name: "Taylor Otwell", Email: "taylor@example.com"}, {Email: "abigail@example.com"}}; !reflect.DeepEqual(m.To, want) {
		t.Errorf("To = %+v", m.To)
	}
	if want := []imap.Address{{Name: "Dries Vints", Email: "dries@example.com"}}; !reflect.DeepEqual(m.Cc, want) {
		t.Errorf("Cc = %+v", m.Cc)
	}
	if m.Bcc != nil || m.ReplyTo != nil || m.Sender != nil {
		t.Errorf("Bcc, ReplyTo, Sender = %v, %v, %v, want none", m.Bcc, m.ReplyTo, m.Sender)
	}
	if m.MessageID != "CAF=xyz123@mail.gmail.com" || !reflect.DeepEqual(m.InReplyTo, []string{"original-1@example.com"}) || !reflect.DeepEqual(m.References, []string{"thread-0@example.com", "original-1@example.com"}) {
		t.Errorf("IDs = %q, %v, %v", m.MessageID, m.InReplyTo, m.References)
	}
	if want := time.Date(2026, 11, 19, 17, 21, 7, 0, time.UTC); !m.Date.Equal(want) {
		t.Errorf("Date = %v, want %v", m.Date, want)
	}
	if strings.TrimSpace(m.Text) != "See you at the café at 10 ☕" || !m.HasTextBody() {
		t.Errorf("Text = %q", m.Text)
	}
	if strings.TrimSpace(m.HTML) != `<div dir="ltr">See you at the <b>café</b> at 10 ☕</div>` || !m.HasHTMLBody() {
		t.Errorf("HTML = %q", m.HTML)
	}
	if m.HasAttachments() {
		t.Errorf("Attachments = %v", m.Attachments)
	}
	if m.Account != "" || m.Folder != "INBOX" || m.UID != 1 || m.Size != int64(len(crlf(gmailAlternative))) || m.InternalDate.IsZero() {
		t.Errorf("Account %q, Folder %q, UID %d, Size %d, InternalDate %v", m.Account, m.Folder, m.UID, m.Size, m.InternalDate)
	}
	if m.Header("subject") != "Re: Café meeting ☕" || m.Header("X-Missing") != "" {
		t.Errorf("Header() = %q, %q", m.Header("subject"), m.Header("X-Missing"))
	}
	if got := m.Headers["Message-Id"]; len(got) != 1 || got[0] != "<CAF=xyz123@mail.gmail.com>" {
		t.Errorf("Headers[Message-Id] = %v", got)
	}
	if m.From[0].String() != `"José García" <jose@gmail.com>` || m.To[1].String() != "abigail@example.com" || (imap.Address{Name: "Undisclosed"}).String() != "Undisclosed" {
		t.Errorf("String() = %s, %s", m.From[0], m.To[1])
	}
}

func TestAMixedMessageWithAttachments(t *testing.T) {
	m := fetchOne(t, thunderbirdMixed)

	if strings.TrimSpace(m.Text) != "Invoice attached." || !strings.Contains(m.HTML, `<img src="cid:logo@laravel.com">`) {
		t.Errorf("Text = %q, HTML = %q", m.Text, m.HTML)
	}
	if m.Header("X-Mailer") != "Thunderbird 128.0" {
		t.Errorf("X-Mailer = %q", m.Header("X-Mailer"))
	}
	if len(m.Attachments) != 3 {
		t.Fatalf("Attachments = %d, want 3", len(m.Attachments))
	}

	logo, pdf, forwarded := m.Attachments[0], m.Attachments[1], m.Attachments[2]
	if logo.Name != "logo.png" || logo.ContentType != "image/png" || logo.Disposition != "inline" || logo.ContentID != "logo@laravel.com" || logo.MimeType() != "image/png" || logo.Extension() != "png" {
		t.Errorf("the logo = %+v, %s", logo, logo.MimeType())
	}
	if logo.Size != len(logo.Content) || !strings.HasPrefix(string(logo.Content), "\x89PNG") {
		t.Errorf("the logo's content = %q", logo.Content)
	}
	if pdf.Name != "отчёт.pdf" || pdf.ContentType != "application/pdf" || pdf.Disposition != "attachment" || pdf.MimeType() != "application/pdf" || pdf.Extension() != "pdf" {
		t.Errorf("the PDF = %q %q %q %s", pdf.Name, pdf.ContentType, pdf.Disposition, pdf.MimeType())
	}
	if forwarded.Name != "Original invoice.eml" || forwarded.ContentType != "message/rfc822" || forwarded.Extension() != "eml" {
		t.Errorf("the forwarded message = %q %q %q", forwarded.Name, forwarded.ContentType, forwarded.Extension())
	}
	inner, err := imap.ParseMessage(forwarded.Content)
	if err != nil || inner.Subject != "Original invoice" || strings.TrimSpace(inner.Text) != "The original." {
		t.Errorf("the forwarded message parses as %+v, %v", inner, err)
	}
}

func TestCharsets(t *testing.T) {
	t.Run("windows-1251 and KOI8-R", func(t *testing.T) {
		m := fetchOne(t, outlookCyrillic)
		if m.Subject != "Привет, мир" || strings.TrimSpace(m.Text) != "Привет, мир!" || !reflect.DeepEqual(m.From, []imap.Address{{Name: "Иван Петров", Email: "ivan@example.ru"}}) {
			t.Errorf("Subject %q, Text %q, From %+v", m.Subject, m.Text, m.From)
		}
	})
	t.Run("8-bit Latin-1 headers", func(t *testing.T) {
		m := fetchOne(t, latin1Raw)
		if m.Subject != "Réunion demain" || strings.TrimSpace(m.Text) != "La réunion est à 9h. À demain!" || !reflect.DeepEqual(m.From, []imap.Address{{Name: "François Müller", Email: "francois@example.fr"}}) {
			t.Errorf("Subject %q, Text %q, From %+v", m.Subject, m.Text, m.From)
		}
		if want := time.Date(2026, 11, 15, 7, 30, 0, 0, time.UTC); !m.Date.Equal(want) {
			t.Errorf("Date = %v, want %v", m.Date, want)
		}
	})
	t.Run("ISO-2022-JP", func(t *testing.T) {
		m := fetchOne(t, japanese)
		if m.Subject != "こんにちは" || strings.TrimSpace(m.Text) != "こんにちは" || m.From[0].Name != "田中" {
			t.Errorf("Subject %q, Text %q, From %+v", m.Subject, m.Text, m.From)
		}
	})
	t.Run("an unknown charset", func(t *testing.T) {
		m := fetchOne(t, unknownCharset)
		if strings.TrimSpace(m.Text) != "Plain ASCII anyway." {
			t.Errorf("Text = %q", m.Text)
		}
	})
}

func TestMessagesThatBreakRules(t *testing.T) {
	t.Run("a cut off multipart keeps what arrived", func(t *testing.T) {
		m := fetchOne(t, truncated)
		if strings.TrimSpace(m.Text) != "The first part made it." {
			t.Errorf("Text = %q", m.Text)
		}
	})

	t.Run("hostile and missing attachment names", func(t *testing.T) {
		m := fetchOne(t, hostileName)
		if len(m.Attachments) != 4 || strings.TrimSpace(m.Text) != "Open me." {
			t.Fatalf("Attachments = %d, Text = %q, want 4 and the first part", len(m.Attachments), m.Text)
		}
		if a := m.Attachments[2]; a.Name != "" || a.SafeName() != "attachment-4.txt" || string(a.Content) != "A text file without a name." {
			t.Errorf("a text attachment without a name = %q, %q, %q", a.Name, a.SafeName(), a.Content)
		}
		// Outlook names some attachments only in Content-Type.
		if a := m.Attachments[3]; a.Name != "счёт.pdf" || a.Disposition != "" {
			t.Errorf("an attachment named in Content-Type = %q, %q", a.Name, a.Disposition)
		}
		if m.Attachments[0].Name != "../../.env" || m.Attachments[0].SafeName() != "env" {
			t.Errorf("Name %q, SafeName %q", m.Attachments[0].Name, m.Attachments[0].SafeName())
		}
		if got := m.Attachments[1].SafeName(); got != "attachment-3.jpg" {
			t.Errorf("an unnamed image's SafeName = %q", got)
		}
	})

	t.Run("one broken message doesn't stop the others", func(t *testing.T) {
		s := startServer(t)
		uids := s.seed("INBOX", plain("a@example.com", "Before", "1"), broken, plain("b@example.com", "After", "2"))
		c := imap.NewClient(s.account())
		defer c.Disconnect()

		got, err := c.Query("INBOX").Get(t.Context())
		if !reflect.DeepEqual(subjects(got), []string{"Before", "After"}) {
			t.Errorf("Get() = %v, want the two good messages", subjects(got))
		}
		errs, ok := errors.AsType[*imap.MessageErrors](err)
		if !ok || len(*errs) != 1 || (*errs)[0].UID != uids[1] || !strings.Contains(err.Error(), "reading the message 2") {
			t.Fatalf("Get() error = %v, want the broken message's", err)
		}
		var one *imap.MessageError
		if !errors.As(err, &one) || one.Err == nil {
			t.Errorf("errors.As(*MessageError) = %v", one)
		}

		var seen []string
		err = c.Query("INBOX").Chunked(t.Context(), 1, func(messages []*imap.Message) error {
			seen = append(seen, subjects(messages)...)
			return nil
		})
		if !reflect.DeepEqual(seen, []string{"Before", "After"}) || !errors.As(err, &one) || one.UID != uids[1] {
			t.Errorf("Chunked() saw %v and returned %v", seen, err)
		}

		if _, err := c.Query("INBOX").Find(t.Context(), uids[1]); !errors.As(err, &one) {
			t.Errorf("Find() of the broken message = %v", err)
		}
	})
}

func TestParseMessage(t *testing.T) {
	m, err := imap.ParseMessage([]byte(crlf(gmailAlternative)))
	if err != nil || m.Subject != "Re: Café meeting ☕" || m.UID != 0 || len(m.Raw) == 0 {
		t.Fatalf("ParseMessage() = %+v, %v", m, err)
	}
	if err := m.SetFlag(t.Context(), "Seen"); !errors.Is(err, imap.ErrDetached) {
		t.Errorf("SetFlag() on a parsed message = %v", err)
	}
	for _, raw := range []string{"", "   \r\n", broken} {
		if _, err := imap.ParseMessage([]byte(raw)); err == nil {
			t.Errorf("ParseMessage(%q) succeeded", raw)
		}
	}

	// A message without a Content-Type is plain text, and a date in an
	// odd layout still parses.
	m, err = imap.ParseMessage([]byte("Subject: Hi\r\nDate: Wed, 18 Nov 2026 09:15 +0000\r\nFrom: undisclosed-recipients:;, bob@example.com, \"Broken <x\r\n\r\nHello"))
	if err != nil || m.Text != "Hello" || m.Date.IsZero() {
		t.Errorf("ParseMessage() = %+v, %v", m, err)
	}
	if len(m.From) == 0 || !reflect.DeepEqual(m.From[len(m.From)-2], imap.Address{Email: "bob@example.com"}) {
		t.Errorf("a malformed From = %+v, want the address that parses kept", m.From)
	}

	m, err = imap.ParseMessage([]byte("Subject: No date\r\nDate: someday\r\n\r\nx"))
	if err != nil || !m.Date.IsZero() {
		t.Errorf("an unreadable date = %v, %v, want the zero time", m.Date, err)
	}

	// An asctime date, a Japanese carrier's address that RFC 5322 doesn't
	// allow, and 8-bit Latin-1 without a declared charset.
	m, err = imap.ParseMessage([]byte("Subject: Caf\xe9\r\nDate: Wed Nov 18 09:15:00 2026\r\nFrom: taro..yamada@docomo.ne.jp\r\n\r\nx"))
	if err != nil {
		t.Fatal(err)
	}
	if m.Subject != "Café" || !m.Date.Equal(time.Date(2026, 11, 18, 9, 15, 0, 0, time.UTC)) || !reflect.DeepEqual(m.From, []imap.Address{{Email: "taro..yamada@docomo.ne.jp"}}) {
		t.Errorf("Subject %q, Date %v, From %+v", m.Subject, m.Date, m.From)
	}
}

func TestFlags(t *testing.T) {
	s := startServer(t)
	uids := s.seed("INBOX", plain("a@example.com", "Hello", "Hi."))
	client := newApp(t, s)
	events := eventtest.New(client)
	c := account(t, client)
	ctx := client.Context()

	m, err := c.Query("INBOX").Find(ctx, uids[0])
	if err != nil {
		t.Fatal(err)
	}
	if m.Account != "default" || m.IsSeen() {
		t.Fatalf("the message = %q, %v", m.Account, m.Flags)
	}

	if err := m.SetFlag(ctx, "seen", `\FLAGGED`, "$Important", " "); err != nil {
		t.Fatal(err)
	}
	if !m.IsSeen() || !m.HasFlag("Flagged") || !m.HasFlag("$Important") || len(m.Flags) != 3 {
		t.Errorf("after SetFlag, Flags = %v", m.Flags)
	}
	events.AssertDispatched(func(e imap.FlagNew) bool {
		return e.Message.UID == m.UID && reflect.DeepEqual(e.Flags, []string{`\Seen`, `\Flagged`, "$Important"})
	})
	if n, _ := c.Query("INBOX").Flagged().Seen().Keyword("$Important").Count(ctx); n != 1 {
		t.Error("the server doesn't have the flags")
	}
	if err := m.SetFlag(ctx, "Seen"); err != nil || len(m.Flags) != 3 {
		t.Errorf("setting a flag again = %v, Flags %v", err, m.Flags)
	}

	if err := m.UnsetFlag(ctx, "flagged", "$important"); err != nil {
		t.Fatal(err)
	}
	if m.HasFlag("Flagged") || m.HasFlag("$Important") || !m.IsSeen() {
		t.Errorf("after UnsetFlag, Flags = %v", m.Flags)
	}
	events.AssertDispatched(func(e imap.FlagDeleted) bool { return reflect.DeepEqual(e.Flags, []string{`\Flagged`, "$important"}) })

	if err := m.MarkAsUnread(ctx); err != nil || m.IsSeen() {
		t.Errorf("MarkAsUnread() = %v, Flags %v", err, m.Flags)
	}
	if err := m.MarkAsRead(ctx); err != nil || !m.IsSeen() {
		t.Errorf("MarkAsRead() = %v, Flags %v", err, m.Flags)
	}
	if n, _ := c.Query("INBOX").Seen().Unflagged().Count(ctx); n != 1 {
		t.Error("the server's flags differ")
	}

	events.AssertDispatchedTimes[imap.FlagNew](3)
	if err := m.SetFlag(ctx); err != nil {
		t.Errorf("SetFlag() without flags = %v", err)
	}
	if err := m.UnsetFlag(ctx, ""); err != nil {
		t.Errorf("UnsetFlag(\"\") = %v", err)
	}
	events.AssertDispatchedTimes[imap.FlagNew](3)
	events.AssertDispatchedTimes[imap.FlagDeleted](2)
}

func TestMoveAndCopy(t *testing.T) {
	for _, rev1 := range []bool{false, true} {
		name := "with MOVE and UIDPLUS"
		if rev1 {
			name = "IMAP4rev1 without MOVE"
		}
		t.Run(name, func(t *testing.T) {
			s := startServer(t, func(o *serverOptions) { o.rev1Only = rev1 })
			s.seed("Archive", plain("x@example.com", "Already archived", "x"))
			uids := s.seed("INBOX", plain("a@example.com", "Move me", "1"), plain("b@example.com", "Copy me", "2"))
			client := newApp(t, s)
			events := eventtest.New(client)
			c := account(t, client)
			ctx := client.Context()

			m, err := c.Query("INBOX").Find(ctx, uids[0])
			if err != nil {
				t.Fatal(err)
			}
			moved, err := m.Move(ctx, "Archive")
			if err != nil {
				t.Fatal(err)
			}
			// The server tells the UID with COPYUID even without UIDPLUS.
			if moved.Folder != "Archive" || moved.UID != 2 || moved.Subject != "Move me" || m.Folder != "INBOX" {
				t.Errorf("Move() = %s %d, the original in %s", moved.Folder, moved.UID, m.Folder)
			}
			events.AssertDispatched(func(e imap.MessageMoved) bool {
				return e.Message.Folder == "INBOX" && e.Moved.Folder == "Archive"
			})

			m, err = c.Query("INBOX").Find(ctx, uids[1])
			if err != nil {
				t.Fatal(err)
			}
			copied, err := m.Copy(ctx, "Trash")
			if err != nil {
				t.Fatal(err)
			}
			if copied.Folder != "Trash" || copied.UID != 1 {
				t.Errorf("Copy() = %s %d", copied.Folder, copied.UID)
			}
			events.AssertDispatched(func(e imap.MessageCopied) bool { return e.Copy.Folder == "Trash" })

			inbox, _ := c.Query("INBOX").Get(ctx)
			archive, _ := c.Query("Archive").Get(ctx)
			trash, _ := c.Query("Trash").Get(ctx)
			// Without UIDPLUS, the original stays flagged as deleted, since
			// EXPUNGE would remove every deleted message of the folder.
			wantInbox := []string{"Copy me"}
			if rev1 {
				wantInbox = []string{"Move me", "Copy me"}
				if !inbox[0].HasFlag(`\Deleted`) {
					t.Errorf("the original of the move isn't flagged as deleted: %v", inbox[0].Flags)
				}
			}
			if !reflect.DeepEqual(subjects(inbox), wantInbox) || !reflect.DeepEqual(subjects(archive), []string{"Already archived", "Move me"}) || !reflect.DeepEqual(subjects(trash), []string{"Copy me"}) {
				t.Errorf("INBOX %v, Archive %v, Trash %v", subjects(inbox), subjects(archive), subjects(trash))
			}

			if _, err := m.Move(ctx, "Nowhere"); err == nil {
				t.Error("moving to a missing folder succeeded")
			}
			if _, err := m.Copy(ctx, "Nowhere"); err == nil {
				t.Error("copying to a missing folder succeeded")
			}
			events.AssertDispatchedTimes[imap.MessageMoved](1)
			events.AssertDispatchedTimes[imap.MessageCopied](1)
		})
	}
}

func TestDeleteAndRestore(t *testing.T) {
	for _, rev1 := range []bool{false, true} {
		t.Run(map[bool]string{false: "UID EXPUNGE", true: "EXPUNGE"}[rev1], func(t *testing.T) {
			s := startServer(t, func(o *serverOptions) { o.rev1Only = rev1 })
			uids := s.seed("INBOX", plain("a@example.com", "Keep", "1"), plain("b@example.com", "Undo", "2"), plain("c@example.com", "Gone", "3"))
			client := newApp(t, s)
			events := eventtest.New(client)
			c := account(t, client)
			ctx := client.Context()

			undo, _ := c.Query("INBOX").Find(ctx, uids[1])
			if err := undo.Delete(ctx, false); err != nil || !undo.HasFlag(`\Deleted`) {
				t.Fatalf("Delete(false) = %v, Flags %v", err, undo.Flags)
			}
			if n, _ := c.Query("INBOX").Deleted().Count(ctx); n != 1 {
				t.Errorf("%d messages are flagged as deleted, want 1", n)
			}
			if err := undo.Restore(ctx); err != nil || undo.HasFlag(`\Deleted`) {
				t.Fatalf("Restore() = %v, Flags %v", err, undo.Flags)
			}
			events.AssertDispatched(func(e imap.MessageRestored) bool { return e.Message.UID == uids[1] })

			keep, _ := c.Query("INBOX").Find(ctx, uids[0])
			if err := keep.Delete(ctx, false); err != nil {
				t.Fatal(err)
			}
			gone, _ := c.Query("INBOX").Find(ctx, uids[2])
			err := gone.Delete(ctx, true)
			// UID EXPUNGE removes only the message. A server without UIDPLUS
			// could only expunge every message flagged as deleted, so Delete
			// refuses before it changes anything.
			want, deleted := []string{"Keep", "Undo"}, 3
			if rev1 {
				want, deleted = []string{"Keep", "Undo", "Gone"}, 2
				if !errors.Is(err, imap.ErrNoUIDPlus) {
					t.Errorf("Delete(true) without UIDPLUS = %v, want ErrNoUIDPlus", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			got, _ := c.Query("INBOX").Get(ctx)
			if !reflect.DeepEqual(subjects(got), want) {
				t.Errorf("after Delete(true), INBOX has %v, want %v", subjects(got), want)
			}
			events.AssertDispatchedTimes[imap.MessageDeleted](deleted)
		})
	}
}

func TestAQueuedMessageReachesItsAccountAgain(t *testing.T) {
	s := startServer(t)
	uids := s.seed("INBOX", plain("a@example.com", "Queued", "1"))
	client := newApp(t, s)
	ctx := client.Context()

	m, err := account(t, client).Query("INBOX").Find(ctx, uids[0])
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(imap.MessageNew{Message: m})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "Raw") {
		t.Errorf("the event's JSON has Raw: %s", encoded)
	}
	var decoded imap.MessageNew
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatal(err)
	}

	if err := decoded.Message.MarkAsRead(ctx); err != nil {
		t.Fatalf("MarkAsRead() on a decoded message = %v", err)
	}
	if n, _ := account(t, client).Query("INBOX").Seen().Count(ctx); n != 1 {
		t.Error("the decoded message didn't reach the server")
	}

	// Without an application, or an account, there's nothing to reach.
	decoded = imap.MessageNew{}
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatal(err)
	}
	if err := decoded.Message.MarkAsRead(t.Context()); !errors.Is(err, imap.ErrDetached) {
		t.Errorf("MarkAsRead() without the application = %v", err)
	}
	decoded.Message.Account = "sales"
	if err := decoded.Message.MarkAsRead(ctx); !errors.Is(err, imap.ErrUnknownAccount) {
		t.Errorf("MarkAsRead() of an unknown account = %v", err)
	}
	for _, change := range []func(m *imap.Message){
		func(m *imap.Message) { m.Account = "" },
		func(m *imap.Message) { m.UID = 0 },
		func(m *imap.Message) { m.Folder = "" },
	} {
		decoded = imap.MessageNew{}
		if err := json.Unmarshal(encoded, &decoded); err != nil {
			t.Fatal(err)
		}
		change(decoded.Message)
		if _, err := decoded.Message.Move(ctx, "Archive"); !errors.Is(err, imap.ErrDetached) {
			t.Errorf("Move() of a message without its account, UID or folder = %v", err)
		}
	}
	for _, op := range []func(m *imap.Message) error{
		func(m *imap.Message) error { _, err := m.Copy(ctx, "Archive"); return err },
		func(m *imap.Message) error { return m.Delete(ctx, true) },
		func(m *imap.Message) error { return m.Restore(ctx) },
	} {
		if err := op(&imap.Message{}); !errors.Is(err, imap.ErrDetached) {
			t.Errorf("a change to a message without an account = %v", err)
		}
	}

	// A copy whose UID the server didn't tell can't be changed either.
	m.UID = 0
	if err := m.MarkAsRead(ctx); !errors.Is(err, imap.ErrDetached) {
		t.Errorf("MarkAsRead() of a message without a UID = %v", err)
	}
}

func TestChangesToAMessageThatIsGoneFail(t *testing.T) {
	s := startServer(t)
	uids := s.seed("INBOX", plain("a@example.com", "Hello", "1"))
	c := imap.NewClient(s.account())
	defer c.Disconnect()
	m, err := c.Query("INBOX").Find(t.Context(), uids[0])
	if err != nil {
		t.Fatal(err)
	}
	m.Folder = "Nowhere"

	if err := m.SetFlag(t.Context(), "Seen"); !errors.Is(err, imap.ErrFolderNotFound) {
		t.Errorf("SetFlag() = %v", err)
	}
	if err := m.Delete(t.Context(), true); !errors.Is(err, imap.ErrFolderNotFound) {
		t.Errorf("Delete() = %v", err)
	}
	if err := m.Restore(t.Context()); !errors.Is(err, imap.ErrFolderNotFound) {
		t.Errorf("Restore() = %v", err)
	}
	if m.IsSeen() || m.HasFlag(`\Deleted`) {
		t.Errorf("failed changes changed Flags to %v", m.Flags)
	}
}

func TestSavingAttachmentsAndMessages(t *testing.T) {
	s := startServer(t)
	s.seed("INBOX", thunderbirdMixed, hostileName)
	client := newApp(t, s, laraveltest.FakeDisk("local", "public"))
	ctx := client.Context()

	got, err := account(t, client).Query("INBOX").Get(ctx)
	if err != nil {
		t.Fatal(err)
	}
	mixed, hostile := got[0], got[1]

	path, err := mixed.Attachments[1].Save(ctx, "invoices/42")
	if err != nil || path != "invoices/42/отчёт.pdf" {
		t.Fatalf("Save() = %q, %v", path, err)
	}
	client.Disk("local").AssertContents(path, string(mixed.Attachments[1].Content))

	path, err = hostile.Attachments[0].SaveTo(ctx, storage.Use("public"), "uploads")
	if err != nil || path != "uploads/env" {
		t.Fatalf("SaveTo() = %q, %v", path, err)
	}
	client.Disk("public").AssertContents("uploads/env", "APP_KEY=leaked")

	if _, err := hostile.Attachments[0].SaveAs(ctx, storage.From(ctx), "../outside"); err == nil {
		t.Error("SaveAs() outside the disk succeeded")
	}
	if path, err := hostile.Attachments[1].SaveAs(ctx, storage.From(ctx), "photos/me.jpg"); err != nil || path != "photos/me.jpg" {
		t.Errorf("SaveAs() = %q, %v", path, err)
	}
	if _, err := hostile.Attachments[1].SaveTo(ctx, nil, "x"); err == nil {
		t.Error("SaveTo(nil) succeeded")
	}
	if _, err := hostile.Attachments[1].SaveAs(ctx, nil, "x"); err == nil {
		t.Error("SaveAs(nil) succeeded")
	}

	if err := mixed.Save(ctx, "mail/42.eml"); err != nil {
		t.Fatal(err)
	}
	client.Disk("local").AssertContents("mail/42.eml", crlf(thunderbirdMixed))
	if err := mixed.SaveTo(ctx, nil, "x.eml"); err == nil {
		t.Error("SaveTo(nil) succeeded")
	}
	if err := (&imap.Message{}).Save(ctx, "x.eml"); err == nil {
		t.Error("saving a message without raw content succeeded")
	}
}

func TestAttachmentNames(t *testing.T) {
	cases := []struct {
		name, contentType, want, ext string
	}{
		{"report.PDF", "application/pdf", "report.PDF", "pdf"},
		{`C:\Users\x\photo.jpg`, "image/jpeg", "photo.jpg", "jpg"},
		{"../../etc/passwd", "", "passwd", ""},
		{"..", "text/plain", "attachment-1.txt", "txt"},
		{" ", "message/rfc822", "attachment-1.eml", "eml"},
		{"a<b>c:d\"e|f?g*h\x00.txt", "", "abcdefgh.txt", "txt"},
		{"", "application/x-unknown-type", "attachment-1", ""},
		{strings.Repeat("я", 150) + ".docx", "", strings.Repeat("я", 97) + ".docx", "docx"},
		{strings.Repeat("a", 210) + "." + strings.Repeat("b", 30), "", strings.Repeat("a", 200), ""},
	}
	for _, tc := range cases {
		a := &imap.Attachment{Name: tc.name, ContentType: tc.contentType}
		if got := a.SafeName(); got != tc.want {
			t.Errorf("SafeName() of %q = %q, want %q", tc.name, got, tc.want)
		}
		if got := a.Extension(); got != tc.ext {
			t.Errorf("Extension() of %q = %q, want %q", tc.name, got, tc.ext)
		}
	}
	if got := (&imap.Attachment{}).MimeType(); got != "application/octet-stream" {
		t.Errorf("MimeType() of nothing = %q", got)
	}
	if got := (&imap.Attachment{Content: []byte("hello"), ContentType: "image/png"}).MimeType(); got != "text/plain" {
		t.Errorf("MimeType() of text sent as an image = %q", got)
	}
}

func TestOnlyClientsOfTheApplicationDispatchEvents(t *testing.T) {
	s := startServer(t)
	uids := s.seed("INBOX", plain("a@example.com", "Hello", "1"))
	client := newApp(t, s)
	events := eventtest.New(client)
	ctx := client.Context()

	standalone := imap.NewClient(s.account())
	defer standalone.Disconnect()
	m, err := standalone.Query("INBOX").Find(ctx, uids[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := m.MarkAsRead(ctx); err != nil {
		t.Fatal(err)
	}
	events.AssertNothingDispatched()

	made := imap.From(ctx).Make(s.account())
	defer made.Disconnect()
	if made.Name() != "" {
		t.Errorf("Make().Name() = %q", made.Name())
	}
	m, err = made.Query("INBOX").Find(ctx, uids[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := m.MarkAsUnread(ctx); err != nil {
		t.Fatal(err)
	}
	events.AssertDispatched(func(e imap.FlagDeleted) bool { return e.Message.Account == "" })
}
