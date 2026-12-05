// Package imap reads mailboxes over IMAP in Laravel Go applications. It is a
// port of webklex/laravel-imap and of webklex/php-imap, on which it is built:
// named accounts from the environment, folders, a query builder for messages,
// decoded headers, bodies and attachments, flags, moving and copying, and an
// imap:idle command that dispatches an event for each new message.
package imap

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/config"
)

// Encryption is how a connection to the server is secured.
type Encryption string

const (
	// SSL connects with TLS from the start, usually on port 993.
	SSL Encryption = "ssl"
	// TLS is the same as SSL, as in the PHP package.
	TLS Encryption = "tls"
	// StartTLS connects in plain text, usually on port 143, and upgrades the
	// connection with STARTTLS before it logs in.
	StartTLS Encryption = "starttls"
	// NoTLS doesn't encrypt the connection, so the password travels in plain
	// text. Use it only for a server on the same machine or in tests.
	NoTLS Encryption = "notls"
)

// Authentication is how an account logs in.
type Authentication string

const (
	// PasswordAuth logs in with LOGIN and the account's password.
	PasswordAuth Authentication = ""
	// OAuth logs in with AUTHENTICATE XOAUTH2 and an access token, as Gmail
	// and Microsoft 365 require.
	OAuth Authentication = "oauth"
)

// Account is how to reach and log in to one mailbox.
type Account struct {
	// Host is the server's host name.
	Host string
	// Port is the server's port, 993 unless set.
	Port int
	// Encryption secures the connection, SSL unless set.
	Encryption Encryption
	// SkipCertValidation turns off the check of the server's certificate,
	// which is on unless set. Set it only for a server with a self-signed
	// certificate you trust: anyone between you and the server could
	// otherwise pose as it and read the password. IMAP_VALIDATE_CERT=false
	// sets it.
	SkipCertValidation bool
	// Username is the name the account logs in with, usually the address.
	Username string
	// Password is the account's password, or its OAuth access token. It is
	// never printed: fmt and slog show it as [redacted], and JSON leaves it
	// out.
	Password string `json:"-"`
	// Authentication is PasswordAuth or OAuth.
	Authentication Authentication
	// Token, when set, returns a fresh OAuth access token each time the
	// client connects, in place of Password, so a long-running imap:idle
	// keeps working after the token it started with expires.
	Token func(ctx context.Context) (string, error) `json:"-"`
	// Timeout limits connecting and logging in, 30 seconds unless set.
	Timeout time.Duration
	// TLSConfig, when set, is the TLS configuration, such as one with a
	// certificate authority of your own. SkipCertValidation still applies.
	TLSConfig *tls.Config `json:"-"`
}

const redacted = "[redacted]"

// Format prints the account with its password redacted, for every verb.
func (a Account) Format(f fmt.State, verb rune) {
	type plain Account
	p := plain(a)
	if p.Password != "" {
		p.Password = redacted
	}
	fmt.Fprintf(f, fmt.FormatString(f, verb), p)
}

// LogValue logs the account without its password.
func (a Account) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("host", a.Host),
		slog.Int("port", a.Port),
		slog.String("encryption", string(a.Encryption)),
		slog.String("username", a.Username),
	)
}

// Order is the order a query returns messages in.
type Order int

const (
	// Ascending returns the oldest messages first.
	Ascending Order = iota
	// Descending returns the newest messages first.
	Descending
)

// Config is the package's settings. Register fills it from the environment,
// then applies the functions passed to [New].
type Config struct {
	// Default is the account that Account("") returns. IMAP_DEFAULT_ACCOUNT
	// sets it, and it is "default" unless set.
	Default string
	// Accounts are the accounts by name. The "default" account reads
	// IMAP_HOST, IMAP_PORT, IMAP_ENCRYPTION, IMAP_VALIDATE_CERT,
	// IMAP_USERNAME, IMAP_PASSWORD, IMAP_AUTHENTICATION and IMAP_TIMEOUT.
	// IMAP_ACCOUNTS lists more names, separated by commas, and each reads
	// the same variables with its name after IMAP_, such as IMAP_GMAIL_HOST,
	// taking the default account's value for each one that isn't set.
	Accounts map[string]Account
	// Order is the order queries return messages in, Ascending unless set.
	Order Order
	// MarkAsRead makes queries mark the messages they fetch as seen. It is
	// off, so fetching leaves messages unread, as the PHP package's
	// FT_PEEK does.
	MarkAsRead bool
	// FetchBody makes queries fetch bodies and attachments, not only
	// headers. It is on unless turned off.
	FetchBody bool
}

// IMAP is the package. Install it with laravel.Options.Packages.
type IMAP struct {
	configure []func(cfg *Config)
	cfg       Config

	// shared are the clients of messages and folders from queued events,
	// one per account, by name.
	sharedMu sync.Mutex
	shared   map[string]*Client
}

// ErrUnknownAccount is the error for an account name the configuration
// doesn't have.
var ErrUnknownAccount = errors.New("imap: no account has this name")

// New returns the package. Each configure function changes the settings that
// Register read from the environment.
func New(configure ...func(cfg *Config)) *IMAP {
	return &IMAP{configure: configure, cfg: defaults(nil)}
}

// defaultAccount is the PHP package's default account.
func defaultAccount() Account {
	return Account{
		Host:       "localhost",
		Port:       993,
		Encryption: SSL,
		Timeout:    30 * time.Second,
	}
}

// defaults returns the settings env gives, or the defaults without env.
func defaults(env *config.Env) Config {
	cfg := Config{
		Default:   "default",
		Accounts:  map[string]Account{"default": defaultAccount()},
		FetchBody: true,
	}
	if env == nil {
		return cfg
	}

	cfg.Default = env.String("IMAP_DEFAULT_ACCOUNT", cfg.Default)
	base := readAccount(env, "IMAP_", defaultAccount())
	cfg.Accounts["default"] = base
	for _, name := range env.List("IMAP_ACCOUNTS") {
		if name == "default" {
			continue
		}
		cfg.Accounts[name] = readAccount(env, "IMAP_"+envName(name)+"_", base)
	}

	return cfg
}

// envName returns name as it appears in a variable's name: upper case, with
// an underscore for each character other than a letter or a digit.
func envName(name string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z':
			return r - 'a' + 'A'
		case r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			return r
		}

		return '_'
	}, name)
}

// readAccount reads an account's variables, which start with prefix, and
// keeps base's value for each one that isn't set.
func readAccount(env *config.Env, prefix string, base Account) Account {
	acc := base
	acc.Host = env.String(prefix+"HOST", base.Host)
	acc.Port = env.Value(prefix+"PORT", base.Port, func(value string) (int, error) {
		port, err := strconv.Atoi(value)
		if err != nil || port < 1 || port > 65535 {
			return 0, errors.New("isn't a port from 1 to 65535")
		}

		return port, nil
	})
	acc.Encryption = env.Value(prefix+"ENCRYPTION", base.Encryption, parseEncryption)
	acc.SkipCertValidation = !env.Bool(prefix+"VALIDATE_CERT", !base.SkipCertValidation)
	// An account on a host of its own doesn't log in with another
	// account's username and password.
	if acc.Host != base.Host {
		base.Username, base.Password = "", ""
	}
	acc.Username = env.String(prefix+"USERNAME", base.Username)
	acc.Password = env.String(prefix+"PASSWORD", base.Password)
	acc.Authentication = env.Value(prefix+"AUTHENTICATION", base.Authentication, parseAuthentication)
	acc.Timeout = env.Value(prefix+"TIMEOUT", base.Timeout, func(value string) (time.Duration, error) {
		seconds, err := strconv.Atoi(value)
		if err != nil || seconds < 1 {
			return 0, errors.New("isn't a whole number of seconds above 0")
		}

		return time.Duration(seconds) * time.Second, nil
	})

	return acc
}

func parseEncryption(value string) (Encryption, error) {
	switch e := Encryption(strings.ToLower(strings.TrimSpace(value))); e {
	case SSL, TLS, StartTLS, NoTLS:
		return e, nil
	case "false", "none", "":
		return NoTLS, nil
	}

	return "", errors.New("isn't one of ssl, tls, starttls or notls")
}

func parseAuthentication(value string) (Authentication, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", "null", "password", "login":
		return PasswordAuth, nil
	case "oauth", "xoauth2":
		return OAuth, nil
	}

	return "", errors.New("isn't oauth, or empty for a password")
}

// Register reads the settings and installs the package's services and the
// imap:idle command.
func (p *IMAP) Register(app *laravel.Registrar) error {
	cfg := defaults(app.Env())
	for _, change := range p.configure {
		change(&cfg)
	}
	if err := cfg.check(); err != nil {
		return err
	}
	p.cfg = cfg

	app.Services(p)
	app.Commands(&IdleCommand{imap: p})

	return nil
}

// check reports a setting the package can't work with.
func (cfg Config) check() error {
	if _, ok := cfg.Accounts[cfg.Default]; !ok {
		return fmt.Errorf("imap: the default account %q isn't one of the accounts (%s): set IMAP_DEFAULT_ACCOUNT to one of them", cfg.Default, strings.Join(slices.Sorted(maps.Keys(cfg.Accounts)), ", "))
	}
	for _, name := range slices.Sorted(maps.Keys(cfg.Accounts)) {
		if err := cfg.Accounts[name].check(); err != nil {
			return fmt.Errorf("imap: the account %q: %w", name, err)
		}
	}

	return nil
}

func (a Account) check() error {
	switch a.Encryption {
	case "", SSL, TLS, StartTLS, NoTLS:
	default:
		return fmt.Errorf("the encryption %q isn't one of ssl, tls, starttls or notls", a.Encryption)
	}
	switch a.Authentication {
	case PasswordAuth, OAuth:
	default:
		return fmt.Errorf("the authentication %q isn't oauth, or empty for a password", a.Authentication)
	}
	if a.Port < 0 || a.Port > 65535 {
		return fmt.Errorf("the port %d isn't from 1 to 65535", a.Port)
	}

	return nil
}

// From returns the package that ctx's application installed. It panics if
// the application didn't list the package.
func From(ctx context.Context) *IMAP {
	return laravel.ServicesOf[*IMAP](ctx)
}

// Config returns the settings the package started with.
func (p *IMAP) Config() Config {
	cfg := p.cfg
	cfg.Accounts = maps.Clone(cfg.Accounts)

	return cfg
}

// Account returns a client for the account with name, or for the default
// account when name is empty. The client connects on its first command; call
// Disconnect when you're done with it. Each call returns a client of its own,
// so requests don't share a connection.
func (p *IMAP) Account(name string) (*Client, error) {
	if name == "" {
		name = p.cfg.Default
	}
	acc, ok := p.cfg.Accounts[name]
	if !ok {
		return nil, fmt.Errorf("%w: %q", ErrUnknownAccount, name)
	}

	return p.client(name, acc), nil
}

// sharedClient returns the client that messages and folders from queued
// events use to reach the account with name. There is one per account, so
// a queue worker keeps one connection to each account rather than opening
// one for every event; it reconnects when the connection breaks.
func (p *IMAP) sharedClient(name string) (*Client, error) {
	p.sharedMu.Lock()
	defer p.sharedMu.Unlock()

	if c, ok := p.shared[name]; ok {
		return c, nil
	}
	c, err := p.Account(name)
	if err != nil {
		return nil, err
	}
	if p.shared == nil {
		p.shared = map[string]*Client{}
	}
	p.shared[name] = c

	return c, nil
}

// Make returns a client for an account that isn't in the configuration,
// such as one a user typed in.
func (p *IMAP) Make(acc Account) *Client {
	return p.client("", acc)
}

func (p *IMAP) client(name string, acc Account) *Client {
	return &Client{name: name, account: acc, options: options{order: p.cfg.Order, markAsRead: p.cfg.MarkAsRead, fetchBody: p.cfg.FetchBody}, imap: p}
}

// NewClient returns a client for acc that works without a Laravel
// application. It dispatches no events, and queries use the default
// settings.
func NewClient(acc Account) *Client {
	return &Client{account: acc, options: options{fetchBody: true}}
}

// inApp reports whether ctx carries an application that installed the
// package, so events can be dispatched and errors reported with it. Laravel
// has no lookup that doesn't panic, so this recovers from ServicesOf's.
func inApp(ctx context.Context) (ok bool) {
	if ctx == nil {
		return false
	}
	defer func() {
		if recover() != nil {
			ok = false
		}
	}()
	laravel.ServicesOf[*IMAP](ctx)

	return true
}
