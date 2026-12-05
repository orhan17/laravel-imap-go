package imap

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	goimap "github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	laravel "go.laravel.com"
	"go.laravel.com/event"
)

// options are the query settings a client takes from the configuration.
type options struct {
	order      Order
	markAsRead bool
	fetchBody  bool
}

// Client is a connection to one account. It connects on its first command
// and reconnects when the connection breaks, so a client that lost its
// connection works again on the next command. A client is safe to use from
// several goroutines, which take turns, as IMAP runs one command at a time
// on a connection.
type Client struct {
	name    string
	account Account
	options options
	imap    *IMAP
	// onData receives what the server sends unasked, for IDLE.
	onData *imapclient.UnilateralDataHandler

	mu       sync.Mutex
	conn     *imapclient.Client
	selected string
}

// ErrNoHost is the error for an account without a host.
var ErrNoHost = errors.New("imap: the account has no host")

// Name returns the account's name in the configuration, or "" for a client
// that Make or NewClient returned.
func (c *Client) Name() string {
	return c.name
}

// Connect connects and logs in, unless the client is connected already.
// Commands connect on their own, so calling Connect first only makes a
// wrong host or password show up early.
func (c *Client) Connect(ctx context.Context) error {
	ctx = orBackground(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()

	_, _, err := c.connectLocked(ctx)

	return err
}

// Reconnect closes the connection and opens a new one.
func (c *Client) Reconnect(ctx context.Context) error {
	ctx = orBackground(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()

	c.closeLocked()
	_, _, err := c.connectLocked(ctx)

	return err
}

// IsConnected reports whether the client has a connection that hasn't
// broken.
func (c *Client) IsConnected() bool {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.aliveLocked()
}

// Disconnect logs out and closes the connection. It waits for the server's
// answer to LOGOUT no longer than the account's Timeout, then closes the
// connection anyway. A command after it connects again.
func (c *Client) Disconnect() error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if !c.aliveLocked() {
		c.closeLocked()
		return nil
	}
	conn := c.conn
	giveUp := time.AfterFunc(c.timeout(), func() { conn.Close() })
	err := conn.Logout().Wait()
	giveUp.Stop()
	c.closeLocked()
	if err != nil {
		return fmt.Errorf("imap: logging out of %s: %w", c.address(), err)
	}

	return nil
}

func (c *Client) aliveLocked() bool {
	if c.conn == nil {
		return false
	}
	select {
	case <-c.conn.Closed():
		return false
	default:
		return true
	}
}

func (c *Client) closeLocked() {
	if c.conn != nil {
		c.conn.Close()
	}
	c.conn, c.selected = nil, ""
}

// connectLocked returns the connection, and whether it is new, after it
// dials one when the client has none or its connection broke.
func (c *Client) connectLocked(ctx context.Context) (*imapclient.Client, bool, error) {
	if c.aliveLocked() {
		return c.conn, false, nil
	}
	c.closeLocked()
	conn, err := c.dial(ctx)
	if err != nil {
		return nil, false, err
	}
	c.conn = conn

	return conn, true, nil
}

// timeout is the account's Timeout, or 30 seconds.
func (c *Client) timeout() time.Duration {
	if c.account.Timeout > 0 {
		return c.account.Timeout
	}

	return 30 * time.Second
}

func (c *Client) address() string {
	port := c.account.Port
	if port == 0 {
		port = 993
	}

	return net.JoinHostPort(c.account.Host, strconv.Itoa(port))
}

func (c *Client) tlsConfig() *tls.Config {
	cfg := &tls.Config{}
	if c.account.TLSConfig != nil {
		cfg = c.account.TLSConfig.Clone()
	}
	if cfg.ServerName == "" {
		cfg.ServerName = c.account.Host
	}
	if c.account.SkipCertValidation {
		cfg.InsecureSkipVerify = true
	}

	return cfg
}

// dial connects and logs in. ctx limits only the dialing and the login: the
// connection doesn't keep it.
func (c *Client) dial(ctx context.Context) (conn *imapclient.Client, err error) {
	acc := c.account
	if acc.Host == "" {
		return nil, ErrNoHost
	}
	ctx, cancel := context.WithTimeout(ctx, c.timeout())
	defer cancel()

	addr := c.address()
	raw, err := (&net.Dialer{}).DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("imap: connecting to %s: %w", addr, err)
	}
	// Closing the socket is the only way to stop go-imap's calls, which
	// take no context.
	stop := context.AfterFunc(ctx, func() { raw.Close() })
	defer func() {
		if !stop() && err == nil {
			err = fmt.Errorf("imap: connecting to %s: %w", addr, ctx.Err())
		}
		if err != nil && conn != nil {
			conn.Close()
			conn = nil
		}
		if err != nil {
			raw.Close()
		}
	}()

	tlsConfig := c.tlsConfig()
	opts := &imapclient.Options{TLSConfig: tlsConfig, UnilateralDataHandler: c.onData}
	switch acc.Encryption {
	case NoTLS:
		conn = imapclient.New(raw, opts)
	case StartTLS:
		conn, err = imapclient.NewStartTLS(raw, opts)
		if err != nil {
			return nil, fmt.Errorf("imap: starting TLS with %s: %w", addr, c.redact(err))
		}
	default:
		secure := tls.Client(raw, tlsConfig)
		if err := secure.HandshakeContext(ctx); err != nil {
			return nil, fmt.Errorf("imap: connecting to %s with TLS: %w", addr, err)
		}
		conn = imapclient.New(secure, opts)
	}
	if err := conn.WaitGreeting(); err != nil {
		return conn, fmt.Errorf("imap: connecting to %s: %w", addr, err)
	}

	if acc.Authentication == OAuth {
		token := acc.Password
		if acc.Token != nil {
			if token, err = acc.Token(ctx); err != nil {
				return conn, fmt.Errorf("imap: getting the OAuth token of %s: %w", acc.Username, err)
			}
		}
		err = conn.Authenticate(&xoauth2{username: acc.Username, token: token})
		if err != nil {
			return conn, fmt.Errorf("imap: logging in to %s as %s with OAuth: %w", addr, acc.Username, redactSecret(err, token))
		}

		return conn, nil
	}
	if err := conn.Login(acc.Username, acc.Password).Wait(); err != nil {
		return conn, fmt.Errorf("imap: logging in to %s as %s: %w", addr, acc.Username, c.redact(err))
	}

	return conn, nil
}

// run runs fn on the connection, after it connects, and selects folder
// unless it's empty. ctx ends fn early by closing the connection, which the
// next command opens again. When read is true, a command that fails because
// a connection kept from before broke runs once more on a new one.
func (c *Client) run(ctx context.Context, folder string, read bool, fn func(conn *imapclient.Client) error) error {
	ctx = orBackground(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()

	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		conn, fresh, err := c.connectLocked(ctx)
		if err != nil {
			return err
		}
		err = c.call(ctx, conn, folder, fn)
		if err == nil || !read || fresh || attempt > 0 || c.aliveLocked() || ctx.Err() != nil {
			return err
		}
	}
}

func (c *Client) call(ctx context.Context, conn *imapclient.Client, folder string, fn func(conn *imapclient.Client) error) error {
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	err := func() error {
		if folder != "" && c.selected != folder {
			if _, err := conn.Select(folder, nil).Wait(); err != nil {
				c.selected = ""
				return folderError(folder, err)
			}
			c.selected = folder
		}

		return fn(conn)
	}()
	if !stop() {
		c.closeLocked()
		return errors.Join(err, ctx.Err())
	}
	// A server's NO or BAD leaves the connection usable. Any other error,
	// such as a write to a socket the server closed, may not have closed
	// go-imap's client yet, so the next command would fail on it too.
	if _, refused := errors.AsType[*goimap.Error](err); !c.aliveLocked() || err != nil && !refused {
		c.closeLocked()
	}

	return err
}

// ErrFolderNotFound is the error for a folder the account doesn't have.
var ErrFolderNotFound = errors.New("imap: the folder doesn't exist")

func folderError(folder string, err error) error {
	if imapErr, ok := errors.AsType[*goimap.Error](err); ok && imapErr.Code == goimap.ResponseCodeNonExistent {
		return fmt.Errorf("%w: %q: %w", ErrFolderNotFound, folder, err)
	}

	return fmt.Errorf("imap: opening the folder %q: %w", folder, err)
}

// redact hides the account's password in err's text, in case a server
// echoes the command that failed.
func (c *Client) redact(err error) error {
	return redactSecret(err, c.account.Password)
}

// redactSecret hides secret in err's text, as it is and as an IMAP quoted
// string escapes it, with a backslash before each " and \.
func redactSecret(err error, secret string) error {
	if err == nil || secret == "" {
		return err
	}
	text := err.Error()
	for _, form := range []string{quoteEscaper.Replace(secret), secret} {
		text = strings.ReplaceAll(text, form, redacted)
	}
	if text == err.Error() {
		return err
	}

	return &redactedError{text: text, err: err}
}

var quoteEscaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`)

// redactedError is an error whose text hides a secret. Unwrap keeps
// errors.Is and errors.As working.
type redactedError struct {
	text string
	err  error
}

func (e *redactedError) Error() string { return e.text }
func (e *redactedError) Unwrap() error { return e.err }

// xoauth2 is the SASL mechanism of Gmail and Microsoft 365, which go-sasl
// doesn't have.
type xoauth2 struct {
	username, token string
}

func (a *xoauth2) Start() (string, []byte, error) {
	return "XOAUTH2", []byte("user=" + a.username + "\x01auth=Bearer " + a.token + "\x01\x01"), nil
}

// Next answers the server's error, a JSON challenge, with an empty
// response, after which the server fails the command.
func (a *xoauth2) Next([]byte) ([]byte, error) {
	return []byte{}, nil
}

func orBackground(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}

	return ctx
}

// dispatch dispatches event with ctx's application, when the client belongs
// to one, and reports a listener's error rather than return it: the change
// on the server is done by then.
func (c *Client) dispatch(ctx context.Context, ev any) {
	if c.imap == nil || !inApp(ctx) {
		return
	}
	if err := event.Dispatch(ctx, ev); err != nil {
		c.report(ctx, fmt.Errorf("imap: a listener of %T failed: %w", ev, err))
	}
}

// report reports err with ctx's application, or logs it without one.
func (c *Client) report(ctx context.Context, err error) {
	if c.imap != nil && inApp(ctx) {
		laravel.Report(ctx, err)
		return
	}
	slog.Default().ErrorContext(orBackground(ctx), err.Error())
}
