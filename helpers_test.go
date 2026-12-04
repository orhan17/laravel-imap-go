package imap_test

import (
	"bufio"
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"math/big"
	"net"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	goimap "github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapserver"
	"github.com/emersion/go-imap/v2/imapserver/imapmemserver"
	"github.com/emersion/go-sasl"
	laravel "go.laravel.com"
	"go.laravel.com/laraveltest"

	imap "github.com/orhan17/laravel-imap-go"
)

const (
	username = "taylor@example.com"
	password = "s3cret-Pa55word"
	token    = "ya29.oauth-access-token"
)

// server is an IMAP server in the test's process, with the memory backend
// of go-imap.
type server struct {
	t    testing.TB
	host string
	port int
	user *imapmemserver.User
	// pool trusts the server's certificate.
	pool *x509.CertPool

	mu      sync.Mutex
	conns   []net.Conn
	idling  int
	selects int
	idled   chan struct{}
	logins  int
}

type serverOptions struct {
	// rev1Only advertises IMAP4rev1 without MOVE and UIDPLUS.
	rev1Only bool
	// implicitTLS serves TLS from the start, as on port 993.
	implicitTLS bool
}

func startServer(t testing.TB, opts ...func(*serverOptions)) *server {
	t.Helper()

	var o serverOptions
	for _, opt := range opts {
		opt(&o)
	}
	cert, pool := selfSigned(t)
	s := &server{t: t, host: "127.0.0.1", pool: pool, idled: make(chan struct{}, 100)}

	backend := imapmemserver.New()
	s.user = imapmemserver.NewUser(username, password)
	for _, name := range []string{"INBOX", "Archive", "INBOX/Projects", "Trash"} {
		if err := s.user.Create(name, nil); err != nil {
			t.Fatal(err)
		}
	}
	backend.AddUser(s.user)

	caps := goimap.CapSet{goimap.CapIMAP4rev1: {}, goimap.CapIMAP4rev2: {}}
	if o.rev1Only {
		caps = goimap.CapSet{goimap.CapIMAP4rev1: {}}
	}
	srv := imapserver.New(&imapserver.Options{
		NewSession: func(*imapserver.Conn) (imapserver.Session, *imapserver.GreetingData, error) {
			s.mu.Lock()
			s.logins++
			s.mu.Unlock()
			inner := backend.NewSession().(imapserver.SessionIMAP4rev2)
			return &oauthSession{SessionIMAP4rev2: inner}, nil, nil
		},
		TLSConfig:    &tls.Config{Certificates: []tls.Certificate{cert}},
		InsecureAuth: true,
		Caps:         caps,
		Logger:       discard{},
		DebugWriter:  idleWatcher{s},
	})

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s.port = ln.Addr().(*net.TCPAddr).Port
	var listener net.Listener = &trackingListener{Listener: ln, s: s}
	if o.implicitTLS {
		listener = tls.NewListener(listener, &tls.Config{Certificates: []tls.Certificate{cert}})
	}
	go srv.Serve(listener)
	t.Cleanup(func() { srv.Close() })

	return s
}

// discard drops the server's logs of connections the tests break.
type discard struct{}

func (discard) Printf(string, ...any) {}

var selectCommand = regexp.MustCompile(`(?m)^[^ *+]+ SELECT `)

// idleWatcher counts the server's "+ idling" answers, so tests know when a
// client idles, and the clients' SELECT commands.
type idleWatcher struct{ s *server }

func (w idleWatcher) Write(p []byte) (int, error) {
	// The writer sees both sides, and the server's answers mention SELECT
	// too, so only a tag followed by SELECT counts.
	if n := len(selectCommand.FindAll(p, -1)); n > 0 {
		w.s.mu.Lock()
		w.s.selects += n
		w.s.mu.Unlock()
	}
	if n := bytes.Count(p, []byte("+ idling")); n > 0 {
		w.s.mu.Lock()
		w.s.idling += n
		w.s.mu.Unlock()
		for range n {
			select {
			case w.s.idled <- struct{}{}:
			default:
			}
		}
	}

	return len(p), nil
}

// waitIdle waits until a client idles. The memory backend starts to watch
// the mailbox just after it answers, and misses a message that arrives in
// between, so waitIdle waits a little more.
func (s *server) waitIdle() {
	s.t.Helper()

	select {
	case <-s.idled:
		time.Sleep(50 * time.Millisecond)
	case <-time.After(10 * time.Second):
		s.t.Fatal("no client started to idle")
	}
}

func (s *server) selected() int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.selects
}

func (s *server) connections() int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.logins
}

// dropConnections breaks every connection, as a server that restarts does.
func (s *server) dropConnections() {
	s.mu.Lock()
	defer s.mu.Unlock()

	for _, c := range s.conns {
		c.Close()
	}
	s.conns = nil
}

type trackingListener struct {
	net.Listener
	s *server
}

func (l *trackingListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err == nil {
		l.s.mu.Lock()
		l.s.conns = append(l.s.conns, c)
		l.s.mu.Unlock()
	}

	return c, err
}

// oauthSession adds XOAUTH2 to the memory backend's sessions.
type oauthSession struct {
	imapserver.SessionIMAP4rev2
}

func (s *oauthSession) AuthenticateMechanisms() []string { return []string{"PLAIN", "XOAUTH2"} }

func (s *oauthSession) Authenticate(mech string) (sasl.Server, error) {
	switch mech {
	case "PLAIN":
		return sasl.NewPlainServer(func(_, user, pass string) error { return s.Login(user, pass) }), nil
	case "XOAUTH2":
		return &xoauth2Server{session: s}, nil
	}

	return nil, errors.New("unsupported mechanism")
}

type xoauth2Server struct {
	session *oauthSession
	failed  bool
}

func (x *xoauth2Server) Next(response []byte) ([]byte, bool, error) {
	if x.failed {
		return nil, true, &goimap.Error{Type: goimap.StatusResponseTypeNo, Code: goimap.ResponseCodeAuthenticationFailed, Text: "invalid token"}
	}
	fields := strings.Split(string(response), "\x01")
	if len(fields) < 2 || fields[0] != "user="+username || fields[1] != "auth=Bearer "+token {
		x.failed = true
		return []byte(`{"status":"401","schemes":"Bearer","scope":"https://mail.google.com/"}`), false, nil
	}

	return nil, true, x.session.Login(username, password)
}

// selfSigned returns a certificate for 127.0.0.1 and a pool that trusts it.
func selfSigned(t testing.TB) (tls.Certificate, *x509.CertPool) {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "127.0.0.1"},
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(parsed)

	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, pool
}

// account returns the test user's account without TLS.
func (s *server) account() imap.Account {
	return imap.Account{Host: s.host, Port: s.port, Encryption: imap.NoTLS, Username: username, Password: password, Timeout: 5 * time.Second}
}

// env returns the variables of the test user's default account.
func (s *server) env() map[string]string {
	return map[string]string{
		"IMAP_HOST":       s.host,
		"IMAP_PORT":       strconv.Itoa(s.port),
		"IMAP_ENCRYPTION": "notls",
		"IMAP_USERNAME":   username,
		"IMAP_PASSWORD":   password,
		"IMAP_TIMEOUT":    "5",
	}
}

// seed stores messages in mailbox, in order, and returns their UIDs.
func (s *server) seed(mailbox string, messages ...string) []uint32 {
	s.t.Helper()

	var uids []uint32
	for _, m := range messages {
		data, err := s.user.Append(mailbox, bytes.NewReader([]byte(crlf(m))), &goimap.AppendOptions{Time: time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)})
		if err != nil {
			s.t.Fatal(err)
		}
		uids = append(uids, uint32(data.UID))
	}

	return uids
}

// seedAt stores a message received at date.
func (s *server) seedAt(mailbox, message string, date time.Time, flags ...goimap.Flag) uint32 {
	s.t.Helper()

	data, err := s.user.Append(mailbox, bytes.NewReader([]byte(crlf(message))), &goimap.AppendOptions{Time: date, Flags: flags})
	if err != nil {
		s.t.Fatal(err)
	}

	return uint32(data.UID)
}

func crlf(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\n", "\r\n")
}

// newApp builds an application with the package, whose default account is
// the server's test user.
func newApp(t testing.TB, s *server, with ...laraveltest.Option) *laraveltest.Client {
	t.Helper()

	return newAppWith(t, s, imap.New(), with...)
}

func newAppWith(t testing.TB, s *server, pkg *imap.IMAP, with ...laraveltest.Option) *laraveltest.Client {
	t.Helper()

	with = append([]laraveltest.Option{laraveltest.Env(s.env())}, with...)

	return laraveltest.New(t, laravel.Options{Packages: []laravel.Package{pkg}}, with...)
}

// account returns a client of the application's default account, which the
// test disconnects at its end.
func account(t testing.TB, client *laraveltest.Client) *imap.Client {
	t.Helper()

	c, err := imap.From(client.Context()).Account("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Disconnect() })

	return c
}

// subjects returns the messages' subjects.
func subjects(messages []*imap.Message) []string {
	out := make([]string, len(messages))
	for i, m := range messages {
		out[i] = m.Subject
	}

	return out
}

// scriptedServer is a server that answers each command line with what
// respond returns for its tag and command, for servers that misbehave.
// "DONE" ends an IDLE without an answer of its own, and an answer of "BYE"
// closes the connection.
func scriptedServer(t testing.TB, respond func(tag, cmd, line string) string) net.Listener {
	t.Helper()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				conn.Write([]byte("* OK ready\r\n"))
				lines := bufio.NewScanner(conn)
				idleTag := ""
				for lines.Scan() {
					line := lines.Text()
					if line == "DONE" {
						conn.Write([]byte(idleTag + " OK idle done\r\n"))
						continue
					}
					tag, rest, _ := strings.Cut(line, " ")
					cmd, _, _ := strings.Cut(rest, " ")
					cmd = strings.ToUpper(cmd)
					if cmd == "IDLE" {
						idleTag = tag
					}
					answer := respond(tag, cmd, line)
					if answer == "BYE" {
						return
					}
					if answer != "" {
						conn.Write([]byte(answer + "\r\n"))
					}
				}
			}()
		}
	}()

	return ln
}

// port returns the port ln listens on.
func port(ln net.Listener) int {
	return ln.Addr().(*net.TCPAddr).Port
}
