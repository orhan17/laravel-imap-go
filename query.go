package imap

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	goimap "github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	"go.laravel.com/pagination"
)

// Query finds messages in a folder. Its methods add criteria, which all
// must match, and return the query, so calls chain:
//
//	messages, err := client.Query("INBOX").Unseen().From("taylor@laravel.com").Limit(10, 1).Get(ctx)
type Query struct {
	client *Client
	// account is the account of a folder that a queued listener received,
	// whose client the query finds when it runs.
	account    string
	folder     string
	criteria   goimap.SearchCriteria
	aboveUID   uint32
	limit      int
	page       int
	order      Order
	markAsRead bool
	fetchBody  bool
}

// Query starts a query for the messages of the folder with path.
func (c *Client) Query(path string) *Query {
	return &Query{client: c, folder: path, page: 1, order: c.options.order, markAsRead: c.options.markAsRead, fetchBody: c.options.fetchBody}
}

// All matches every message, as a query without criteria does.
func (q *Query) All() *Query { return q }

// Seen matches messages with the \Seen flag.
func (q *Query) Seen() *Query { return q.flag(goimap.FlagSeen, true) }

// Unseen matches messages without the \Seen flag.
func (q *Query) Unseen() *Query { return q.flag(goimap.FlagSeen, false) }

// Flagged matches messages with the \Flagged flag.
func (q *Query) Flagged() *Query { return q.flag(goimap.FlagFlagged, true) }

// Unflagged matches messages without the \Flagged flag.
func (q *Query) Unflagged() *Query { return q.flag(goimap.FlagFlagged, false) }

// Answered matches messages with the \Answered flag.
func (q *Query) Answered() *Query { return q.flag(goimap.FlagAnswered, true) }

// Unanswered matches messages without the \Answered flag.
func (q *Query) Unanswered() *Query { return q.flag(goimap.FlagAnswered, false) }

// Deleted matches messages with the \Deleted flag.
func (q *Query) Deleted() *Query { return q.flag(goimap.FlagDeleted, true) }

// Undeleted matches messages without the \Deleted flag.
func (q *Query) Undeleted() *Query { return q.flag(goimap.FlagDeleted, false) }

// Draft matches messages with the \Draft flag.
func (q *Query) Draft() *Query { return q.flag(goimap.FlagDraft, true) }

// Keyword matches messages with the keyword flag, such as "$Important".
func (q *Query) Keyword(keyword string) *Query { return q.flag(goimap.Flag(keyword), true) }

// Unkeyword matches messages without the keyword flag.
func (q *Query) Unkeyword(keyword string) *Query { return q.flag(goimap.Flag(keyword), false) }

func (q *Query) flag(flag goimap.Flag, set bool) *Query {
	if flag == "" {
		return q
	}
	if set {
		q.criteria.Flag = append(q.criteria.Flag, flag)
	} else {
		q.criteria.NotFlag = append(q.criteria.NotFlag, flag)
	}

	return q
}

// Since matches messages the server received on or after date's day.
func (q *Query) Since(date time.Time) *Query {
	if !date.IsZero() {
		q.criteria.And(&goimap.SearchCriteria{Since: day(date)})
	}

	return q
}

// Before matches messages the server received before date's day.
func (q *Query) Before(date time.Time) *Query {
	if !date.IsZero() {
		q.criteria.And(&goimap.SearchCriteria{Before: day(date)})
	}

	return q
}

// On matches messages the server received on date's day.
func (q *Query) On(date time.Time) *Query {
	if !date.IsZero() {
		q.criteria.And(&goimap.SearchCriteria{Since: day(date), Before: day(date).AddDate(0, 0, 1)})
	}

	return q
}

// day returns date's day at midnight UTC, as IMAP compares only days.
func day(date time.Time) time.Time {
	y, m, d := date.Date()

	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

// From matches messages whose From header contains value.
func (q *Query) From(value string) *Query { return q.Header("From", value) }

// To matches messages whose To header contains value.
func (q *Query) To(value string) *Query { return q.Header("To", value) }

// Cc matches messages whose Cc header contains value.
func (q *Query) Cc(value string) *Query { return q.Header("Cc", value) }

// Bcc matches messages whose Bcc header contains value.
func (q *Query) Bcc(value string) *Query { return q.Header("Bcc", value) }

// Subject matches messages whose subject contains value.
func (q *Query) Subject(value string) *Query { return q.Header("Subject", value) }

// MessageID matches the message with the Message-ID id.
func (q *Query) MessageID(id string) *Query {
	return q.Header("Message-ID", "<"+strings.Trim(id, "<>")+">")
}

// InReplyTo matches messages that answer the message with the Message-ID id.
func (q *Query) InReplyTo(id string) *Query {
	return q.Header("In-Reply-To", "<"+strings.Trim(id, "<>")+">")
}

// IsXSpam matches messages that a spam filter flagged with X-Spam-Flag: YES.
func (q *Query) IsXSpam() *Query { return q.Header("X-Spam-Flag", "YES") }

// NoXSpam matches messages that a spam filter passed with X-Spam-Flag: NO.
func (q *Query) NoXSpam() *Query { return q.Header("X-Spam-Flag", "NO") }

// Header matches messages whose header with name contains value. An empty
// value matches messages that have the header.
func (q *Query) Header(name, value string) *Query {
	if name != "" {
		q.criteria.Header = append(q.criteria.Header, goimap.SearchCriteriaHeaderField{Key: name, Value: value})
	}

	return q
}

// Body matches messages whose body contains value.
func (q *Query) Body(value string) *Query {
	if value != "" {
		q.criteria.Body = append(q.criteria.Body, value)
	}

	return q
}

// Text matches messages whose header or body contains value.
func (q *Query) Text(value string) *Query {
	if value != "" {
		q.criteria.Text = append(q.criteria.Text, value)
	}

	return q
}

// Larger matches messages of more than size bytes.
func (q *Query) Larger(size int64) *Query {
	q.criteria.And(&goimap.SearchCriteria{Larger: size})

	return q
}

// Smaller matches messages of fewer than size bytes.
func (q *Query) Smaller(size int64) *Query {
	q.criteria.And(&goimap.SearchCriteria{Smaller: size})

	return q
}

// UID matches the messages with the UIDs.
func (q *Query) UID(uids ...uint32) *Query {
	set := goimap.UIDSet{}
	for _, uid := range uids {
		if uid > 0 {
			set.AddNum(goimap.UID(uid))
		}
	}
	if len(set) == 0 {
		// No UID matches nothing, rather than every message.
		set.AddNum(goimap.UID(^uint32(0)))
	}
	q.criteria.UID = append(q.criteria.UID, set)

	return q
}

// AfterUID matches the messages whose UID is above uid, such as the ones
// that arrived after the last one you read.
func (q *Query) AfterUID(uid uint32) *Query {
	if uid == ^uint32(0) {
		return q.UID()
	}
	q.aboveUID = max(q.aboveUID, uid)
	// The highest UID rather than *, since uid+1:* also matches the last
	// message when its UID is below uid+1, which Search's filter can't undo
	// inside Not or Or.
	q.criteria.UID = append(q.criteria.UID, goimap.UIDSet{goimap.UIDRange{Start: goimap.UID(uid + 1), Stop: goimap.UID(^uint32(0))}})

	return q
}

// Not matches messages that the criteria build adds don't match:
//
//	q.Not(func(q *imap.Query) { q.From("newsletter@example.com") })
func (q *Query) Not(build func(q *Query)) *Query {
	if build == nil {
		return q
	}
	sub := &Query{}
	build(sub)
	q.criteria.Not = append(q.criteria.Not, sub.criteria)

	return q
}

// Or matches messages that either one's criteria or the other's match:
//
//	q.Or(func(q *imap.Query) { q.From("taylor") }, func(q *imap.Query) { q.From("jess") })
func (q *Query) Or(either, or func(q *Query)) *Query {
	if either == nil || or == nil {
		return q
	}
	a, b := &Query{}, &Query{}
	either(a)
	or(b)
	q.criteria.Or = append(q.criteria.Or, [2]goimap.SearchCriteria{a.criteria, b.criteria})

	return q
}

// When runs build on the query when condition is true, for criteria that
// depend on input.
func (q *Query) When(condition bool, build func(q *Query)) *Query {
	if condition && build != nil {
		build(q)
	}

	return q
}

// Unless runs build on the query when condition is false.
func (q *Query) Unless(condition bool, build func(q *Query)) *Query {
	return q.When(!condition, build)
}

// Limit returns at most limit messages, from page, which starts at 1. A
// limit of 0 returns every message.
func (q *Query) Limit(limit, page int) *Query {
	q.limit, q.page = max(limit, 0), max(page, 1)

	return q
}

// OrderAsc returns the oldest messages first.
func (q *Query) OrderAsc() *Query {
	q.order = Ascending

	return q
}

// OrderDesc returns the newest messages first.
func (q *Query) OrderDesc() *Query {
	q.order = Descending

	return q
}

// LeaveUnread fetches messages without marking them as seen.
func (q *Query) LeaveUnread() *Query {
	q.markAsRead = false

	return q
}

// MarkAsRead marks the messages the query fetches as seen.
func (q *Query) MarkAsRead() *Query {
	q.markAsRead = true

	return q
}

// FetchBody chooses whether the query fetches bodies and attachments, or
// only headers, which is faster for a list of subjects.
func (q *Query) FetchBody(fetch bool) *Query {
	q.fetchBody = fetch

	return q
}

// String returns the query's criteria, for debugging.
func (q *Query) String() string {
	return fmt.Sprintf("%s: %+v", q.folder, q.criteria)
}

// conn returns the query's client, which a query of a folder from a queued
// event finds through ctx's application.
func (q *Query) conn(ctx context.Context) (*Client, error) {
	if q.client != nil {
		return q.client, nil
	}
	c, err := sharedClient(ctx, q.account)
	if err != nil {
		return nil, err
	}
	q.client = c

	return c, nil
}

// Search returns the UIDs of the messages that match, in the query's order,
// without a limit.
func (q *Query) Search(ctx context.Context) ([]uint32, error) {
	if q.folder == "" {
		return nil, fmt.Errorf("%w: the query has no folder", ErrFolderNotFound)
	}
	c, err := q.conn(ctx)
	if err != nil {
		return nil, err
	}
	var found []goimap.UID
	err = c.run(ctx, q.folder, true, func(conn *imapclient.Client) error {
		data, err := conn.UIDSearch(&q.criteria, nil).Wait()
		if err != nil {
			return err
		}
		found = data.AllUIDs()

		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("imap: searching %q: %w", q.folder, err)
	}

	uids := make([]uint32, 0, len(found))
	for _, uid := range found {
		// A range such as 5:* matches the last message even when its UID
		// is below 5.
		if uint32(uid) > q.aboveUID {
			uids = append(uids, uint32(uid))
		}
	}
	slices.Sort(uids)
	uids = slices.Compact(uids)
	if q.order == Descending {
		slices.Reverse(uids)
	}

	return uids, nil
}

// Count returns how many messages match.
func (q *Query) Count(ctx context.Context) (int, error) {
	uids, err := q.Search(ctx)

	return len(uids), err
}

// Get returns the messages that match, in the query's order, within its
// limit. A message that can't be read doesn't stop the others: Get returns
// the messages it read and a *MessageErrors with the ones it couldn't.
func (q *Query) Get(ctx context.Context) ([]*Message, error) {
	uids, err := q.Search(ctx)
	if err != nil {
		return nil, err
	}
	if q.limit > 0 {
		uids = pageOf(uids, (q.page-1)*q.limit, q.limit)
	}

	return q.fetch(ctx, uids)
}

func pageOf(uids []uint32, offset, size int) []uint32 {
	if offset < 0 || offset >= len(uids) {
		return nil
	}

	return uids[offset:min(offset+size, len(uids))]
}

// Find returns the message with uid, or ErrMessageNotFound.
func (q *Query) Find(ctx context.Context, uid uint32) (*Message, error) {
	if uid == 0 {
		return nil, fmt.Errorf("%w: the UID 0", ErrMessageNotFound)
	}
	messages, err := q.fetch(ctx, []uint32{uid})
	if err != nil {
		return nil, err
	}
	if len(messages) == 0 {
		return nil, fmt.Errorf("%w: the UID %d in %q", ErrMessageNotFound, uid, q.folder)
	}

	return messages[0], nil
}

// ErrMessageNotFound is the error for a UID that no message has.
var ErrMessageNotFound = errors.New("imap: no message has this UID")

// Chunked fetches the messages that match size at a time, in the query's
// order, and calls fn with each chunk, so a large folder doesn't have to fit
// in memory. It stops when fn returns an error, and returns it. Messages
// that can't be read are left out of their chunk, and Chunked returns a
// *MessageErrors with them after it's done.
func (q *Query) Chunked(ctx context.Context, size int, fn func(messages []*Message) error) error {
	if fn == nil {
		return errors.New("imap: Chunked needs a function")
	}
	uids, err := q.Search(ctx)
	if err != nil {
		return err
	}
	if q.limit > 0 {
		uids = pageOf(uids, (q.page-1)*q.limit, q.limit)
	}
	size = max(size, 1)

	var failed MessageErrors
	for chunk := range slices.Chunk(uids, size) {
		messages, err := q.fetch(ctx, chunk)
		if errs, ok := errors.AsType[*MessageErrors](err); ok {
			failed = append(failed, *errs...)
		} else if err != nil {
			return err
		}
		if len(messages) == 0 {
			continue
		}
		if err := fn(messages); err != nil {
			return err
		}
	}
	if len(failed) > 0 {
		return &failed
	}

	return nil
}

// Paginate returns page of the messages that match, such as r.Page(15) in a
// handler, for a list with links to the other pages.
func (q *Query) Paginate(ctx context.Context, page pagination.Page) (*pagination.Paginator[*Message], error) {
	uids, err := q.Search(ctx)
	if err != nil {
		return nil, err
	}
	messages, err := q.fetch(ctx, pageOf(uids, page.Offset(), max(page.Size, 1)))
	if _, ok := errors.AsType[*MessageErrors](err); err != nil && !ok {
		return nil, err
	}

	return pagination.New(messages, len(uids), page), err
}

// ErrUnreadable matches each message a query couldn't read, as in
// errors.Is(err, imap.ErrUnreadable).
var ErrUnreadable = errors.New("imap: a message can't be read")

// MessageError is a message that couldn't be read.
type MessageError struct {
	UID uint32
	Err error
}

func (e *MessageError) Error() string {
	return "imap: reading the message " + strconv.FormatUint(uint64(e.UID), 10) + ": " + e.Err.Error()
}

// Unwrap returns ErrUnreadable and the reason.
func (e *MessageError) Unwrap() []error { return []error{ErrUnreadable, e.Err} }

// MessageErrors are the messages a query couldn't read.
type MessageErrors []*MessageError

func (e *MessageErrors) Error() string {
	texts := make([]string, len(*e))
	for i, err := range *e {
		texts[i] = err.Error()
	}

	return strings.Join(texts, "; ")
}

// Unwrap returns each message's error.
func (e *MessageErrors) Unwrap() []error {
	errs := make([]error, len(*e))
	for i, err := range *e {
		errs[i] = err
	}

	return errs
}

// fetch returns the messages with uids, in their order.
func (q *Query) fetch(ctx context.Context, uids []uint32) ([]*Message, error) {
	if len(uids) == 0 {
		return []*Message{}, nil
	}
	section := &goimap.FetchItemBodySection{Peek: !q.markAsRead}
	if !q.fetchBody {
		section = &goimap.FetchItemBodySection{Peek: true, Specifier: goimap.PartSpecifierHeader}
	}
	options := &goimap.FetchOptions{UID: true, Flags: true, InternalDate: true, RFC822Size: true, BodySection: []*goimap.FetchItemBodySection{section}}

	set := goimap.UIDSet{}
	for _, uid := range uids {
		set.AddNum(goimap.UID(uid))
	}
	fetched := map[uint32]*imapclient.FetchMessageBuffer{}
	c, err := q.conn(ctx)
	if err != nil {
		return nil, err
	}
	err = c.run(ctx, q.folder, true, func(conn *imapclient.Client) error {
		clear(fetched)
		cmd := conn.Fetch(set, options)
		for data := cmd.Next(); data != nil; data = cmd.Next() {
			buf, err := data.Collect()
			if err != nil {
				cmd.Close()
				return err
			}
			if buf.UID != 0 {
				fetched[uint32(buf.UID)] = buf
			}
		}

		return cmd.Close()
	})
	if err != nil {
		return nil, fmt.Errorf("imap: fetching messages from %q: %w", q.folder, err)
	}

	messages := make([]*Message, 0, len(uids))
	var failed MessageErrors
	for _, uid := range uids {
		buf := fetched[uid]
		if buf == nil {
			// Deleted since the search.
			continue
		}
		m, err := q.message(buf, section)
		if err != nil {
			failed = append(failed, &MessageError{UID: uid, Err: err})
			continue
		}
		messages = append(messages, m)
	}
	if len(failed) > 0 {
		return messages, &failed
	}

	return messages, nil
}

func (q *Query) message(buf *imapclient.FetchMessageBuffer, section *goimap.FetchItemBodySection) (*Message, error) {
	m, err := parseMessage(buf.FindBodySection(section), q.fetchBody)
	if err != nil {
		return nil, err
	}
	m.Account, m.Folder, m.UID = q.client.name, q.folder, uint32(buf.UID)
	m.InternalDate, m.Size = buf.InternalDate, buf.RFC822Size
	m.Flags = make([]string, 0, len(buf.Flags))
	for _, f := range buf.Flags {
		m.Flags = append(m.Flags, string(f))
	}
	if q.markAsRead && q.fetchBody && !m.HasFlag(`\Seen`) {
		m.Flags = append(m.Flags, `\Seen`)
	}
	m.client = q.client

	return m, nil
}
