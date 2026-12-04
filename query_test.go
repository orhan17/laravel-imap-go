package imap_test

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	goimap "github.com/emersion/go-imap/v2"
	"go.laravel.com/pagination"

	imap "github.com/orhan17/laravel-imap-go"
)

// seedInbox stores five messages in INBOX, received a day apart from
// 2026-11-01, with flags:
//
//	1 Welcome         taylor@laravel.com  seen
//	2 Invoice 42      billing@stripe.com  flagged
//	3 Weekly digest   news@laravel.com    seen, answered, $Newsletter
//	4 Invoice 43      billing@stripe.com
//	5 Lunch?          abigail@example.com draft, X-Spam-Flag: YES
func seedInbox(s *server) {
	day := func(n int) time.Time { return time.Date(2026, 11, n, 9, 0, 0, 0, time.UTC) }
	s.seedAt("INBOX", plain("Taylor Otwell <taylor@laravel.com>", "Welcome", "Welcome to Laravel."), day(1), goimap.FlagSeen)
	s.seedAt("INBOX", plain("billing@stripe.com", "Invoice 42", "Amount due: 42 EUR."), day(2), goimap.FlagFlagged)
	s.seedAt("INBOX", plain("news@laravel.com", "Weekly digest", "Laravel Go is out."), day(3), goimap.FlagSeen, goimap.FlagAnswered, "$Newsletter")
	s.seedAt("INBOX", plain("billing@stripe.com", "Invoice 43", "Amount due: 43 EUR."), day(4))
	s.seedAt("INBOX", strings.Replace(plain("abigail@example.com", "Lunch?", "Pizza at noon?"), "MIME-Version", "X-Spam-Flag: YES\nMIME-Version", 1), day(5), goimap.FlagDraft)
}

func TestQueryCriteria(t *testing.T) {
	s := startServer(t)
	seedInbox(s)
	c := imap.NewClient(s.account())
	defer c.Disconnect()
	// The day counts in the date's own zone: 00:30 in Baku is the day
	// before in UTC.
	nov := func(n int) time.Time { return time.Date(2026, 11, n, 0, 30, 0, 0, time.FixedZone("Baku", 4*3600)) }

	cases := []struct {
		name  string
		build func(q *imap.Query) *imap.Query
		want  []string
	}{
		{"all", func(q *imap.Query) *imap.Query { return q.All() }, []string{"Welcome", "Invoice 42", "Weekly digest", "Invoice 43", "Lunch?"}},
		{"unseen", func(q *imap.Query) *imap.Query { return q.Unseen() }, []string{"Invoice 42", "Invoice 43", "Lunch?"}},
		{"seen", func(q *imap.Query) *imap.Query { return q.Seen() }, []string{"Welcome", "Weekly digest"}},
		{"flagged", func(q *imap.Query) *imap.Query { return q.Flagged() }, []string{"Invoice 42"}},
		{"unflagged", func(q *imap.Query) *imap.Query { return q.Unflagged().Unseen() }, []string{"Invoice 43", "Lunch?"}},
		{"answered", func(q *imap.Query) *imap.Query { return q.Answered() }, []string{"Weekly digest"}},
		{"unanswered", func(q *imap.Query) *imap.Query { return q.Unanswered().Seen() }, []string{"Welcome"}},
		{"draft", func(q *imap.Query) *imap.Query { return q.Draft() }, []string{"Lunch?"}},
		{"deleted", func(q *imap.Query) *imap.Query { return q.Deleted() }, []string{}},
		{"undeleted", func(q *imap.Query) *imap.Query { return q.Undeleted().Flagged() }, []string{"Invoice 42"}},
		{"keyword", func(q *imap.Query) *imap.Query { return q.Keyword("$Newsletter") }, []string{"Weekly digest"}},
		{"unkeyword", func(q *imap.Query) *imap.Query { return q.Unkeyword("$Newsletter").Seen() }, []string{"Welcome"}},
		{"empty keyword", func(q *imap.Query) *imap.Query { return q.Keyword("").Seen() }, []string{"Welcome", "Weekly digest"}},
		{"since", func(q *imap.Query) *imap.Query { return q.Since(nov(4)) }, []string{"Invoice 43", "Lunch?"}},
		{"before", func(q *imap.Query) *imap.Query { return q.Before(nov(2)) }, []string{"Welcome"}},
		{"on", func(q *imap.Query) *imap.Query { return q.On(nov(3)) }, []string{"Weekly digest"}},
		{"between", func(q *imap.Query) *imap.Query { return q.Since(nov(2)).Before(nov(4)) }, []string{"Invoice 42", "Weekly digest"}},
		{"zero dates", func(q *imap.Query) *imap.Query {
			return q.Since(time.Time{}).Before(time.Time{}).On(time.Time{}).Seen()
		}, []string{"Welcome", "Weekly digest"}},
		{"from", func(q *imap.Query) *imap.Query { return q.From("stripe.com") }, []string{"Invoice 42", "Invoice 43"}},
		{"to", func(q *imap.Query) *imap.Query { return q.To("abigail@").Draft() }, []string{"Lunch?"}},
		{"cc", func(q *imap.Query) *imap.Query { return q.Cc("nobody") }, []string{}},
		{"bcc", func(q *imap.Query) *imap.Query { return q.Bcc("nobody") }, []string{}},
		{"subject", func(q *imap.Query) *imap.Query { return q.Subject("invoice") }, []string{"Invoice 42", "Invoice 43"}},
		{"body", func(q *imap.Query) *imap.Query { return q.Body("43 EUR") }, []string{"Invoice 43"}},
		{"empty body", func(q *imap.Query) *imap.Query { return q.Body("").Text("").Flagged() }, []string{"Invoice 42"}},
		{"text", func(q *imap.Query) *imap.Query { return q.Text("Laravel") }, []string{"Welcome", "Weekly digest"}},
		{"header", func(q *imap.Query) *imap.Query { return q.Header("X-Spam-Flag", "") }, []string{"Lunch?"}},
		{"empty header name", func(q *imap.Query) *imap.Query { return q.Header("", "x").Flagged() }, []string{"Invoice 42"}},
		{"spam", func(q *imap.Query) *imap.Query { return q.IsXSpam() }, []string{"Lunch?"}},
		{"no spam", func(q *imap.Query) *imap.Query { return q.NoXSpam() }, []string{}},
		{"message id", func(q *imap.Query) *imap.Query { return q.MessageID("<invoice-43@example.com>") }, []string{"Invoice 43"}},
		{"message id without brackets", func(q *imap.Query) *imap.Query { return q.MessageID("welcome@example.com") }, []string{"Welcome"}},
		{"in reply to", func(q *imap.Query) *imap.Query { return q.InReplyTo("nothing@example.com") }, []string{}},
		{"larger", func(q *imap.Query) *imap.Query { return q.Larger(1).Flagged() }, []string{"Invoice 42"}},
		{"smaller", func(q *imap.Query) *imap.Query { return q.Smaller(10) }, []string{}},
		{"uid", func(q *imap.Query) *imap.Query { return q.UID(2, 0, 4) }, []string{"Invoice 42", "Invoice 43"}},
		{"no uid", func(q *imap.Query) *imap.Query { return q.UID() }, []string{}},
		{"after uid", func(q *imap.Query) *imap.Query { return q.AfterUID(3) }, []string{"Invoice 43", "Lunch?"}},
		{"after the last uid", func(q *imap.Query) *imap.Query { return q.AfterUID(5) }, []string{}},
		{"after the highest uid", func(q *imap.Query) *imap.Query { return q.AfterUID(^uint32(0)) }, []string{}},
		{"after uid 0", func(q *imap.Query) *imap.Query { return q.AfterUID(0).Flagged() }, []string{"Invoice 42"}},
		{"not", func(q *imap.Query) *imap.Query {
			return q.Not(func(q *imap.Query) { q.From("stripe.com") }).Unseen()
		}, []string{"Lunch?"}},
		{"nil not", func(q *imap.Query) *imap.Query { return q.Not(nil).Flagged() }, []string{"Invoice 42"}},
		{"or", func(q *imap.Query) *imap.Query {
			return q.Or(func(q *imap.Query) { q.Flagged() }, func(q *imap.Query) { q.Draft() })
		}, []string{"Invoice 42", "Lunch?"}},
		{"nil or", func(q *imap.Query) *imap.Query { return q.Or(nil, func(q *imap.Query) { q.Draft() }).Flagged() }, []string{"Invoice 42"}},
		{"or with nil", func(q *imap.Query) *imap.Query { return q.Or(func(q *imap.Query) { q.Draft() }, nil).Flagged() }, []string{"Invoice 42"}},
		{"when", func(q *imap.Query) *imap.Query {
			return q.When(true, func(q *imap.Query) { q.Flagged() }).When(false, func(q *imap.Query) { q.Draft() }).When(true, nil)
		}, []string{"Invoice 42"}},
		{"unless", func(q *imap.Query) *imap.Query {
			return q.Unless(false, func(q *imap.Query) { q.Draft() }).Unless(true, func(q *imap.Query) { q.Flagged() })
		}, []string{"Lunch?"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tc.build(c.Query("INBOX")).Get(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(subjects(got), tc.want) {
				t.Errorf("Get() = %v, want %v", subjects(got), tc.want)
			}
		})
	}
}

func TestLimitPagesAndOrder(t *testing.T) {
	s := startServer(t)
	seedInbox(s)
	c := imap.NewClient(s.account())
	defer c.Disconnect()

	cases := []struct {
		name  string
		build func(q *imap.Query) *imap.Query
		want  []string
	}{
		{"first page", func(q *imap.Query) *imap.Query { return q.Limit(2, 1) }, []string{"Welcome", "Invoice 42"}},
		{"second page", func(q *imap.Query) *imap.Query { return q.Limit(2, 2) }, []string{"Weekly digest", "Invoice 43"}},
		{"last page", func(q *imap.Query) *imap.Query { return q.Limit(2, 3) }, []string{"Lunch?"}},
		{"past the end", func(q *imap.Query) *imap.Query { return q.Limit(2, 4) }, []string{}},
		{"page 0 is page 1", func(q *imap.Query) *imap.Query { return q.Limit(1, 0) }, []string{"Welcome"}},
		{"no limit", func(q *imap.Query) *imap.Query { return q.Limit(0, 3) }, []string{"Welcome", "Invoice 42", "Weekly digest", "Invoice 43", "Lunch?"}},
		{"a negative limit", func(q *imap.Query) *imap.Query { return q.Limit(-1, 1).Unseen() }, []string{"Invoice 42", "Invoice 43", "Lunch?"}},
		{"newest first", func(q *imap.Query) *imap.Query { return q.OrderDesc().Limit(2, 1) }, []string{"Lunch?", "Invoice 43"}},
		{"newest first, page 2", func(q *imap.Query) *imap.Query { return q.OrderDesc().Limit(2, 2) }, []string{"Weekly digest", "Invoice 42"}},
		{"back to oldest first", func(q *imap.Query) *imap.Query { return q.OrderDesc().OrderAsc().Limit(1, 1) }, []string{"Welcome"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tc.build(c.Query("INBOX")).Get(t.Context())
			if err != nil || !reflect.DeepEqual(subjects(got), tc.want) {
				t.Errorf("Get() = %v, %v, want %v", subjects(got), err, tc.want)
			}
		})
	}

	desc := imap.New(func(cfg *imap.Config) { cfg.Order = imap.Descending })
	client := newAppWith(t, s, desc)
	got, err := account(t, client).Query("INBOX").Limit(1, 1).Get(client.Context())
	if err != nil || !reflect.DeepEqual(subjects(got), []string{"Lunch?"}) {
		t.Errorf("with Order Descending in the config, Get() = %v, %v", subjects(got), err)
	}
}

func TestCountSearchAndFind(t *testing.T) {
	s := startServer(t)
	seedInbox(s)
	c := imap.NewClient(s.account())
	defer c.Disconnect()

	if n, err := c.Query("INBOX").Unseen().Count(t.Context()); err != nil || n != 3 {
		t.Errorf("Count() = %d, %v", n, err)
	}
	if uids, err := c.Query("INBOX").Unseen().OrderDesc().Limit(1, 1).Search(t.Context()); err != nil || !reflect.DeepEqual(uids, []uint32{5, 4, 2}) {
		t.Errorf("Search() = %v, %v, want every UID, newest first", uids, err)
	}
	if n, err := c.Query("Archive").Count(t.Context()); err != nil || n != 0 {
		t.Errorf("Count() of an empty folder = %d, %v", n, err)
	}
	if got, err := c.Query("Archive").Get(t.Context()); err != nil || got == nil || len(got) != 0 {
		t.Errorf("Get() of an empty folder = %v, %v, want an empty slice", got, err)
	}

	m, err := c.Query("INBOX").Find(t.Context(), 3)
	if err != nil || m.Subject != "Weekly digest" || m.UID != 3 || m.Folder != "INBOX" {
		t.Errorf("Find(3) = %+v, %v", m, err)
	}
	for _, uid := range []uint32{0, 99} {
		if _, err := c.Query("INBOX").Find(t.Context(), uid); !errors.Is(err, imap.ErrMessageNotFound) {
			t.Errorf("Find(%d) error = %v", uid, err)
		}
	}

	for _, folder := range []string{"Nowhere", ""} {
		if _, err := c.Query(folder).Get(t.Context()); !errors.Is(err, imap.ErrFolderNotFound) {
			t.Errorf("Get() in %q = %v, want ErrFolderNotFound", folder, err)
		}
	}
	if s := c.Query("INBOX").Unseen().String(); !strings.Contains(s, "INBOX") || !strings.Contains(s, `\Seen`) {
		t.Errorf("String() = %s", s)
	}
}

func TestChunkedFetchesInChunks(t *testing.T) {
	s := startServer(t)
	seedInbox(s)
	c := imap.NewClient(s.account())
	defer c.Disconnect()

	var chunks [][]string
	err := c.Query("INBOX").OrderDesc().Chunked(t.Context(), 2, func(messages []*imap.Message) error {
		chunks = append(chunks, subjects(messages))
		return nil
	})
	want := [][]string{{"Lunch?", "Invoice 43"}, {"Weekly digest", "Invoice 42"}, {"Welcome"}}
	if err != nil || !reflect.DeepEqual(chunks, want) {
		t.Errorf("Chunked() = %v, %v, want %v", chunks, err, want)
	}

	chunks = nil
	err = c.Query("INBOX").Limit(3, 1).Chunked(t.Context(), 0, func(messages []*imap.Message) error {
		chunks = append(chunks, subjects(messages))
		return nil
	})
	if err != nil || len(chunks) != 3 {
		t.Errorf("Chunked() with a size of 0 and a limit of 3 = %v, %v, want 3 chunks of 1", chunks, err)
	}

	stop := errors.New("stop")
	calls := 0
	err = c.Query("INBOX").Chunked(t.Context(), 1, func([]*imap.Message) error {
		calls++
		return stop
	})
	if !errors.Is(err, stop) || calls != 1 {
		t.Errorf("Chunked() = %v after %d calls, want the function's error at once", err, calls)
	}
	if err := c.Query("INBOX").Chunked(t.Context(), 1, nil); err == nil {
		t.Error("Chunked() without a function succeeded")
	}
	if err := c.Query("Nowhere").Chunked(t.Context(), 1, func([]*imap.Message) error { return nil }); !errors.Is(err, imap.ErrFolderNotFound) {
		t.Errorf("Chunked() in a missing folder = %v", err)
	}
}

func TestPaginateReturnsAPaginator(t *testing.T) {
	s := startServer(t)
	seedInbox(s)
	c := imap.NewClient(s.account())
	defer c.Disconnect()

	page, err := c.Query("INBOX").Paginate(t.Context(), pagination.Page{Number: 2, Size: 2})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(subjects(page.Items()), []string{"Weekly digest", "Invoice 43"}) || page.Total() != 5 || page.LastPage() != 3 || page.CurrentPage() != 2 {
		t.Errorf("Paginate() = %v, total %d, last page %d", subjects(page.Items()), page.Total(), page.LastPage())
	}

	page, err = c.Query("INBOX").Paginate(t.Context(), pagination.Page{Number: 9, Size: 0})
	if err != nil || len(page.Items()) != 0 || page.Total() != 5 {
		t.Errorf("Paginate() past the end = %v, %v", subjects(page.Items()), err)
	}
	if _, err := c.Query("Nowhere").Paginate(t.Context(), pagination.Page{}); !errors.Is(err, imap.ErrFolderNotFound) {
		t.Errorf("Paginate() in a missing folder = %v", err)
	}
}

func TestFetchingLeavesMessagesUnreadUnlessAsked(t *testing.T) {
	s := startServer(t)
	seedInbox(s)
	c := imap.NewClient(s.account())
	defer c.Disconnect()

	if _, err := c.Query("INBOX").Unseen().Get(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n, _ := c.Query("INBOX").Unseen().Count(t.Context()); n != 3 {
		t.Errorf("after a query, %d messages are unseen, want 3", n)
	}

	got, err := c.Query("INBOX").Unseen().MarkAsRead().Limit(1, 1).Get(t.Context())
	if err != nil || len(got) != 1 || !got[0].IsSeen() {
		t.Fatalf("MarkAsRead().Get() = %v, %v", got, err)
	}
	if n, _ := c.Query("INBOX").Unseen().Count(t.Context()); n != 2 {
		t.Errorf("after MarkAsRead, %d messages are unseen, want 2", n)
	}

	if _, err := c.Query("INBOX").MarkAsRead().LeaveUnread().Get(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n, _ := c.Query("INBOX").Unseen().Count(t.Context()); n != 2 {
		t.Errorf("after LeaveUnread, %d messages are unseen, want 2", n)
	}

	client := newAppWith(t, s, imap.New(func(cfg *imap.Config) { cfg.MarkAsRead = true }))
	if _, err := account(t, client).Query("INBOX").Get(client.Context()); err != nil {
		t.Fatal(err)
	}
	if n, _ := c.Query("INBOX").Unseen().Count(t.Context()); n != 0 {
		t.Errorf("with MarkAsRead in the config, %d messages are unseen after a query, want 0", n)
	}
}

func TestFetchBodyFalseFetchesOnlyHeaders(t *testing.T) {
	s := startServer(t)
	s.seed("INBOX", thunderbirdMixed)
	c := imap.NewClient(s.account())
	defer c.Disconnect()

	got, err := c.Query("INBOX").FetchBody(false).MarkAsRead().Get(t.Context())
	if err != nil || len(got) != 1 {
		t.Fatalf("Get() = %v, %v", got, err)
	}
	m := got[0]
	if m.Subject != "Invoice and logo" || m.Text != "" || m.HTML != "" || len(m.Attachments) != 0 || m.Size < 1000 || len(m.Raw) >= int(m.Size) {
		t.Errorf("a message without its body = %q, text %q, %d attachments, size %d, raw %d bytes", m.Subject, m.Text, len(m.Attachments), m.Size, len(m.Raw))
	}
	if m.IsSeen() {
		t.Error("fetching headers marked the message as read")
	}
	if n, _ := c.Query("INBOX").Unseen().Count(t.Context()); n != 1 {
		t.Error("fetching headers marked the message as read on the server")
	}

	client := newAppWith(t, s, imap.New(func(cfg *imap.Config) { cfg.FetchBody = false }))
	got, err = account(t, client).Query("INBOX").Get(client.Context())
	if err != nil || len(got) != 1 || got[0].Text != "" {
		t.Errorf("with FetchBody off in the config, Get() = %v, %v", got, err)
	}
	got, err = account(t, client).Query("INBOX").FetchBody(true).Get(client.Context())
	if err != nil || len(got) != 1 || got[0].Text == "" {
		t.Errorf("FetchBody(true) = %v, %v", got, err)
	}
}
