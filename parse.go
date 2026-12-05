package imap

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"mime"
	netmail "net/mail"
	"net/textproto"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/emersion/go-message"
	"github.com/emersion/go-message/charset"
	"github.com/emersion/go-message/mail"
)

// maxDepth limits how deep multiparts nest, against messages built to
// exhaust the parser.
const maxDepth = 32

// ParseMessage parses raw, a whole message as RFC 5322 text, such as an
// .eml file, as the PHP package's Message::fromString does. The message has
// no client, so it can't change flags or move.
func ParseMessage(raw []byte) (*Message, error) {
	return parseMessage(raw, true)
}

func parseMessage(raw []byte, withBody bool) (*Message, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, errors.New("imap: the message is empty")
	}
	e, err := message.Read(bytes.NewReader(raw))
	if err != nil && !message.IsUnknownCharset(err) && !message.IsUnknownEncoding(err) {
		return nil, fmt.Errorf("imap: reading the message's header: %w", err)
	}

	m := &Message{Raw: raw, Headers: map[string][]string{}}
	fields := e.Header.Fields()
	for fields.Next() {
		key := canonicalKey(fields.Key())
		m.Headers[key] = append(m.Headers[key], fields.Value())
	}
	cs := m.charset()
	h := mail.Header{Header: e.Header}

	m.Subject = decodeWords(h.Get("Subject"), cs)
	m.Date = parseDate(h.Get("Date"))
	m.MessageID = strings.Trim(strings.TrimSpace(h.Get("Message-Id")), "<>")
	m.InReplyTo = msgIDs(h.Get("In-Reply-To"))
	m.References = msgIDs(h.Get("References"))
	m.From = addresses(h.Get("From"), cs)
	m.Sender = addresses(h.Get("Sender"), cs)
	m.ReplyTo = addresses(h.Get("Reply-To"), cs)
	m.To = addresses(h.Get("To"), cs)
	m.Cc = addresses(h.Get("Cc"), cs)
	m.Bcc = addresses(h.Get("Bcc"), cs)

	if withBody {
		(&bodyParser{m: m}).walk(e, 0)
	}

	return m, nil
}

type bodyParser struct {
	m     *Message
	parts int
}

// walk reads e's bodies and attachments. It keeps what it read of a part
// that breaks off, such as a multipart without its closing boundary, rather
// than fail the whole message.
func (p *bodyParser) walk(e *message.Entity, depth int) {
	if depth > maxDepth {
		return
	}
	if mr := e.MultipartReader(); mr != nil {
		for {
			part, err := mr.NextPart()
			if errors.Is(err, io.EOF) {
				return
			}
			if err != nil && !message.IsUnknownCharset(err) && !message.IsUnknownEncoding(err) {
				return
			}
			p.walk(part, depth+1)
		}
	}
	p.parts++

	mediaType, params, _ := e.Header.ContentType()
	if mediaType == "" {
		mediaType = "text/plain"
	}
	disposition, _, _ := e.Header.ContentDisposition()
	name := attachmentName(e.Header)
	body, _ := io.ReadAll(e.Body)

	isText := mediaType == "text/plain" || mediaType == "text/html"
	if isText && disposition != "attachment" && name == "" {
		text := toUTF8(body, params["charset"])
		if mediaType == "text/html" {
			p.m.HTML += text
		} else {
			p.m.Text += text
		}
		return
	}

	if name == "" && mediaType == "message/rfc822" {
		if inner, err := parseMessage(body, false); err == nil && inner.Subject != "" {
			name = inner.Subject + ".eml"
		}
	}
	p.m.Attachments = append(p.m.Attachments, &Attachment{
		Name:        name,
		ContentType: mediaType,
		Disposition: disposition,
		ContentID:   strings.Trim(e.Header.Get("Content-Id"), "<> "),
		Size:        len(body),
		Content:     body,
		index:       p.parts,
	})
}

// attachmentName returns a part's file name, from Content-Disposition, or
// from Content-Type's name, decoded.
func attachmentName(h message.Header) string {
	name, _ := (&mail.AttachmentHeader{Header: h}).Filename()

	return name
}

// canonicalKey is the canonical form of a header's name, such as
// "Message-Id".
func canonicalKey(name string) string {
	return textproto.CanonicalMIMEHeaderKey(strings.TrimSpace(name))
}

// wordDecoder decodes RFC 2047 words in any charset go-message knows.
var wordDecoder = &mime.WordDecoder{CharsetReader: charset.Reader}

// decodeWords decodes RFC 2047 words, such as "=?UTF-8?B?...?=", in s. Text
// in 8 bits outside such words, which some mailers send, is read in cs, the
// message's charset, or Latin-1 without one.
func decodeWords(s, cs string) string {
	s = toUTF8([]byte(s), cs)
	decoded, err := wordDecoder.DecodeHeader(s)
	if err != nil {
		return s
	}

	return decoded
}

// toUTF8 returns b as UTF-8. A body is decoded by go-message already, so b
// is UTF-8 unless its charset is unknown or wrong; then b is read in cs, or
// Latin-1, which can't fail.
func toUTF8(b []byte, cs string) string {
	if utf8.Valid(b) {
		return string(b)
	}
	for _, name := range []string{cs, "iso-8859-1"} {
		if name == "" || strings.EqualFold(name, "utf-8") || strings.EqualFold(name, "us-ascii") {
			continue
		}
		r, err := charset.Reader(name, bytes.NewReader(b))
		if err != nil {
			continue
		}
		if out, err := io.ReadAll(r); err == nil && utf8.Valid(out) {
			return string(out)
		}
	}

	return strings.ToValidUTF8(string(b), "�")
}

func contentTypeCharset(value string) string {
	_, params, err := mime.ParseMediaType(value)
	if err != nil {
		return ""
	}

	return params["charset"]
}

// dateLayouts are layouts of dates that net/mail doesn't parse, seen in real
// mail.
var dateLayouts = []string{
	"Mon, 2 Jan 2006 15:04:05 -0700 (MST)",
	"Mon, 2 Jan 2006 15:04:05 MST",
	"2 Jan 2006 15:04:05 -0700",
	"Mon, 2 Jan 2006 15:04 -0700",
	"Mon, 02 Jan 2006 15:04:05 -0700",
	"Mon Jan 2 15:04:05 2006",
	time.RFC3339,
}

// obsoleteZones are the zone names RFC 5322 still accepts, by their offsets.
var obsoleteZones = map[string]string{
	"UT": "+0000", "GMT": "+0000", "Z": "+0000",
	"EST": "-0500", "EDT": "-0400", "CST": "-0600", "CDT": "-0500",
	"MST": "-0700", "MDT": "-0600", "PST": "-0800", "PDT": "-0700",
}

// numericZone replaces a date's zone name with its offset, since Go reads an
// unknown name as UTC. It returns false for a zone name with no known
// offset, such as CET, and drops a name that follows an offset.
func numericZone(value string) (string, bool) {
	i := strings.LastIndexByte(value, ' ')
	if i < 0 {
		return value, true
	}
	zone := value[i+1:]
	if offset, ok := obsoleteZones[strings.ToUpper(zone)]; ok {
		return value[:i+1] + offset, true
	}
	if strings.IndexFunc(zone, func(r rune) bool { return !unicode.IsLetter(r) }) >= 0 {
		return value, true
	}
	before := strings.TrimSpace(value[:i])
	if j := strings.LastIndexByte(before, ' '); j >= 0 && len(before)-j == 6 && strings.ContainsAny(before[j+1:j+2], "+-") {
		return before, true
	}

	return value, false
}

// parseDate parses a Date header, or returns the zero time for one that
// can't be read, as the PHP package's fallback_date does.
func parseDate(value string) time.Time {
	value = strings.TrimSpace(value)
	if value == "" {
		return time.Time{}
	}
	value, ok := numericZone(value)
	if !ok {
		return time.Time{}
	}
	if t, err := netmail.ParseDate(value); err == nil {
		return t
	}
	for _, layout := range dateLayouts {
		if t, err := time.Parse(layout, value); err == nil {
			return t
		}
	}

	return time.Time{}
}

// msgIDs returns the message IDs in a header such as References, without
// their angle brackets.
func msgIDs(value string) []string {
	return strings.Fields(strings.NewReplacer("<", " ", ">", " ", ",", " ").Replace(value))
}

// addressParser decodes names in any charset go-message knows.
var addressParser = &netmail.AddressParser{WordDecoder: wordDecoder}

// addresses parses an address list. A list that doesn't parse as a whole
// keeps each address that does, and the rest as names, so a malformed
// header doesn't lose its senders.
func addresses(value, cs string) []Address {
	value = strings.TrimSpace(toUTF8([]byte(value), cs))
	if value == "" {
		return nil
	}
	if list, err := addressParser.ParseList(value); err == nil {
		return toAddresses(list)
	}

	var out []Address
	for part := range strings.SplitSeq(value, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if a, err := addressParser.Parse(part); err == nil {
			out = append(out, Address{Name: a.Name, Email: a.Address})
			continue
		}
		if strings.Contains(part, "@") && !strings.ContainsAny(part, " <>\"") {
			out = append(out, Address{Email: part})
			continue
		}
		out = append(out, Address{Name: decodeWords(part, cs)})
	}

	return out
}

func toAddresses(list []*netmail.Address) []Address {
	out := make([]Address, 0, len(list))
	for _, a := range list {
		out = append(out, Address{Name: a.Name, Email: a.Address})
	}

	return out
}
