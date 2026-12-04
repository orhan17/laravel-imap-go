package imap_test

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	imap "github.com/orhan17/laravel-imap-go"
)

func TestAClientConnectsOnItsFirstCommand(t *testing.T) {
	s := startServer(t)
	c := imap.NewClient(s.account())
	defer c.Disconnect()

	if c.IsConnected() {
		t.Fatal("a new client is connected")
	}
	if _, err := c.Folders(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !c.IsConnected() || s.connections() != 1 {
		t.Errorf("IsConnected() = %v after %d connections, want one connection", c.IsConnected(), s.connections())
	}

	// The connection is kept for the next command.
	if _, err := c.Folders(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := c.Connect(t.Context()); err != nil {
		t.Fatal(err)
	}
	if s.connections() != 1 {
		t.Errorf("the client connected %d times, want once", s.connections())
	}

	if err := c.Disconnect(); err != nil {
		t.Fatal(err)
	}
	if c.IsConnected() {
		t.Error("the client is connected after Disconnect")
	}
	if err := c.Disconnect(); err != nil {
		t.Errorf("a second Disconnect = %v", err)
	}
	if _, err := c.Folders(t.Context()); err != nil || s.connections() != 2 {
		t.Errorf("a command after Disconnect = %v with %d connections, want a new connection", err, s.connections())
	}
}

func TestAWrongPasswordFailsWithoutShowingIt(t *testing.T) {
	s := startServer(t)
	acc := s.account()
	acc.Password = "wrong-" + password
	c := imap.NewClient(acc)

	err := c.Connect(t.Context())
	if err == nil {
		t.Fatal("Connect() succeeded with a wrong password")
	}
	if strings.Contains(err.Error(), acc.Password) || !strings.Contains(err.Error(), "logging in to") || !strings.Contains(err.Error(), username) {
		t.Errorf("Connect() error = %v", err)
	}
	if c.IsConnected() {
		t.Error("a client that couldn't log in is connected")
	}
}

func TestAServerThatEchoesThePasswordDoesntLeakIt(t *testing.T) {
	ln := scriptedServer(t, func(tag, cmd, line string) string {
		if cmd == "LOGIN" {
			return tag + " NO [AUTHENTICATIONFAILED] Unknown command: " + line
		}
		return tag + " OK done"
	})

	acc := imap.Account{Host: "127.0.0.1", Port: port(ln), Encryption: imap.NoTLS, Username: username, Password: password}
	err := imap.NewClient(acc).Connect(t.Context())
	if err == nil || strings.Contains(err.Error(), password) || !strings.Contains(err.Error(), "[redacted]") {
		t.Errorf("Connect() error = %v, want the password redacted", err)
	}
}

func TestStartTLSAndImplicitTLS(t *testing.T) {
	t.Run("starttls", func(t *testing.T) {
		s := startServer(t)
		acc := s.account()
		acc.Encryption, acc.TLSConfig, acc.ValidateCert = imap.StartTLS, &tls.Config{RootCAs: s.pool}, true
		c := imap.NewClient(acc)
		defer c.Disconnect()
		if err := c.Connect(t.Context()); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("ssl", func(t *testing.T) {
		s := startServer(t, func(o *serverOptions) { o.implicitTLS = true })
		acc := s.account()
		acc.Encryption, acc.TLSConfig, acc.ValidateCert = imap.SSL, &tls.Config{RootCAs: s.pool}, true
		c := imap.NewClient(acc)
		defer c.Disconnect()
		if _, err := c.Folders(t.Context()); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("an untrusted certificate", func(t *testing.T) {
		s := startServer(t, func(o *serverOptions) { o.implicitTLS = true })
		acc := s.account()
		acc.Encryption, acc.ValidateCert = imap.TLS, true
		if err := imap.NewClient(acc).Connect(t.Context()); err == nil || !strings.Contains(err.Error(), "certificate") {
			t.Errorf("Connect() error = %v, want a certificate error", err)
		}

		acc.ValidateCert = false
		c := imap.NewClient(acc)
		defer c.Disconnect()
		if err := c.Connect(t.Context()); err != nil {
			t.Errorf("Connect() without validating the certificate = %v", err)
		}
	})

	t.Run("an untrusted certificate with starttls", func(t *testing.T) {
		s := startServer(t)
		acc := s.account()
		acc.Encryption, acc.ValidateCert = imap.StartTLS, true
		if err := imap.NewClient(acc).Connect(t.Context()); err == nil || !strings.Contains(err.Error(), "starting TLS") {
			t.Errorf("Connect() error = %v, want a TLS error", err)
		}
	})
}

func TestOAuthLogsInWithXOAUTH2(t *testing.T) {
	s := startServer(t)

	acc := s.account()
	acc.Authentication, acc.Password = imap.OAuth, token
	c := imap.NewClient(acc)
	defer c.Disconnect()
	if err := c.Connect(t.Context()); err != nil {
		t.Fatalf("Connect() with the token in Password = %v", err)
	}

	acc.Password = ""
	calls := 0
	acc.Token = func(ctx context.Context) (string, error) {
		calls++
		return token, nil
	}
	c = imap.NewClient(acc)
	defer c.Disconnect()
	if err := c.Connect(t.Context()); err != nil || calls != 1 {
		t.Fatalf("Connect() with Token = %v after %d calls", err, calls)
	}
	s.dropConnections()
	if _, err := c.Folders(t.Context()); err != nil || calls != 2 {
		t.Errorf("a reconnect = %v after %d calls, want a fresh token", err, calls)
	}

	acc.Token = func(context.Context) (string, error) { return "expired-token", nil }
	err := imap.NewClient(acc).Connect(t.Context())
	if err == nil || !strings.Contains(err.Error(), "with OAuth") || strings.Contains(err.Error(), "expired-token") {
		t.Errorf("Connect() with a wrong token = %v", err)
	}

	acc.Token = func(context.Context) (string, error) { return "", errors.New("refresh token revoked") }
	if err := imap.NewClient(acc).Connect(t.Context()); err == nil || !strings.Contains(err.Error(), "refresh token revoked") {
		t.Errorf("Connect() when the token can't be had = %v", err)
	}
}

func TestAClientReconnectsAfterTheConnectionBreaks(t *testing.T) {
	s := startServer(t)
	s.seed("INBOX", plain("a@example.com", "Hello", "Hi."))
	c := imap.NewClient(s.account())
	defer c.Disconnect()

	if n, err := c.Query("INBOX").Count(t.Context()); err != nil || n != 1 {
		t.Fatalf("Count() = %d, %v", n, err)
	}
	s.dropConnections()
	deadline := time.Now().Add(5 * time.Second)
	for c.IsConnected() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if c.IsConnected() {
		t.Fatal("the client didn't notice the broken connection")
	}
	if n, err := c.Query("INBOX").Count(t.Context()); err != nil || n != 1 {
		t.Errorf("Count() after the connection broke = %d, %v", n, err)
	}
	if s.connections() != 2 {
		t.Errorf("the client connected %d times, want twice", s.connections())
	}

	if err := c.Reconnect(t.Context()); err != nil || s.connections() != 3 {
		t.Errorf("Reconnect() = %v after %d connections", err, s.connections())
	}
}

func TestTheContextLimitsConnectingAndCommands(t *testing.T) {
	s := startServer(t)
	c := imap.NewClient(s.account())
	defer c.Disconnect()

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := c.Connect(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("Connect() with a canceled context = %v", err)
	}
	if _, err := c.Folders(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("Folders() with a canceled context = %v", err)
	}

	// A nil context is taken as context.Background, rather than panic.
	//lint:ignore SA1012 the test checks that nil doesn't panic
	if _, err := c.Folders(nil); err != nil {
		t.Errorf("Folders(nil) = %v", err)
	}
	//lint:ignore SA1012 the test checks that nil doesn't panic
	if err := c.Reconnect(nil); err != nil {
		t.Errorf("Reconnect(nil) = %v", err)
	}
}

func TestAContextThatEndsDuringACommandBreaksOnlyThatCommand(t *testing.T) {
	// A server that logs in, then answers nothing.
	ln := scriptedServer(t, func(tag, cmd, _ string) string {
		switch cmd {
		case "CAPABILITY":
			return "* CAPABILITY IMAP4rev1\r\n" + tag + " OK done"
		case "LOGIN":
			return tag + " OK logged in"
		}
		return ""
	})

	acc := imap.Account{Host: "127.0.0.1", Port: port(ln), Encryption: imap.NoTLS, Username: username, Password: password}
	c := imap.NewClient(acc)
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := c.Folders(ctx)
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 5*time.Second {
		t.Errorf("Folders() = %v after %v, want the deadline at once", err, time.Since(start))
	}
	if c.IsConnected() {
		t.Error("the client kept the connection of a command it broke off")
	}
}

func TestConnectingFails(t *testing.T) {
	if err := imap.NewClient(imap.Account{}).Connect(t.Context()); !errors.Is(err, imap.ErrNoHost) {
		t.Errorf("Connect() without a host = %v", err)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	err = imap.NewClient(imap.Account{Host: "127.0.0.1", Port: port, Encryption: imap.NoTLS, Password: password}).Connect(t.Context())
	if err == nil || !strings.Contains(err.Error(), "connecting to 127.0.0.1:") || strings.Contains(err.Error(), password) {
		t.Errorf("Connect() to a closed port = %v", err)
	}

	// A server that accepts but never greets runs into the timeout.
	silent, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()
	go func() {
		conn, err := silent.Accept()
		if err == nil {
			defer conn.Close()
			conn.Read(make([]byte, 1))
		}
	}()
	start := time.Now()
	err = imap.NewClient(imap.Account{Host: "127.0.0.1", Port: silent.Addr().(*net.TCPAddr).Port, Encryption: imap.NoTLS, Timeout: 200 * time.Millisecond}).Connect(t.Context())
	if err == nil || time.Since(start) > 5*time.Second {
		t.Errorf("Connect() to a silent server = %v after %v", err, time.Since(start))
	}
}

func TestAnAccountWithoutAPortUses993(t *testing.T) {
	err := imap.NewClient(imap.Account{Host: "127.0.0.1", Encryption: imap.NoTLS, Timeout: time.Second}).Connect(t.Context())
	if err == nil || !strings.Contains(err.Error(), "127.0.0.1:993") {
		t.Errorf("Connect() = %v, want an attempt on port 993", err)
	}
}

func TestARefusedCommandKeepsTheConnection(t *testing.T) {
	s := startServer(t)
	c := imap.NewClient(s.account())
	defer c.Disconnect()

	if _, err := c.Query("Nowhere").Count(t.Context()); !errors.Is(err, imap.ErrFolderNotFound) {
		t.Fatalf("Count() = %v", err)
	}
	if _, err := c.Query("INBOX").Count(t.Context()); err != nil {
		t.Fatal(err)
	}
	if s.connections() != 1 {
		t.Errorf("the client connected %d times, want once: a NO doesn't break a connection", s.connections())
	}
	if _, err := c.Query("INBOX").Unseen().Count(t.Context()); err != nil {
		t.Fatal(err)
	}
	if s.selected() != 2 {
		t.Errorf("the client sent SELECT %d times, want twice: INBOX stays selected", s.selected())
	}

	acc := s.account()
	acc.Password = ""
	if err := imap.NewClient(acc).Connect(t.Context()); err == nil || strings.Contains(err.Error(), "[redacted]") {
		t.Errorf("Connect() without a password = %v, want nothing redacted", err)
	}
}

func TestAReadRunsAgainOnANewConnectionWhenAKeptOneBroke(t *testing.T) {
	// The first connection breaks on its first LIST, as a connection that
	// a router dropped while it was kept does.
	var mu sync.Mutex
	logins, lists, creates := 0, 0, 0
	ln := scriptedServer(t, func(tag, cmd, _ string) string {
		mu.Lock()
		defer mu.Unlock()
		switch cmd {
		case "CAPABILITY":
			return "* CAPABILITY IMAP4rev1\r\n" + tag + " OK done"
		case "LOGIN":
			logins++
			return tag + " OK logged in"
		case "LIST", "CREATE":
			if cmd == "CREATE" {
				creates++
			}
			lists++
			if lists == 1 {
				return "BYE"
			}
			return "* LIST () \"/\" INBOX\r\n" + tag + " OK done"
		}
		return tag + " OK done"
	})
	acc := imap.Account{Host: "127.0.0.1", Port: port(ln), Encryption: imap.NoTLS, Username: username, Password: password}

	c := imap.NewClient(acc)
	defer c.Disconnect()
	if err := c.Connect(t.Context()); err != nil {
		t.Fatal(err)
	}
	folders, err := c.Folders(t.Context())
	mu.Lock()
	n := logins
	mu.Unlock()
	if err != nil || len(folders) != 1 || n != 2 {
		t.Errorf("Folders() = %v, %v after %d logins, want INBOX from a second connection", folders, err, n)
	}

	// A change isn't run again, as it may have been done.
	mu.Lock()
	lists = 0
	mu.Unlock()
	if _, err := c.CreateFolder(t.Context(), "New"); err == nil {
		t.Error("CreateFolder() on a connection that broke succeeded")
	}
	mu.Lock()
	if creates != 1 {
		t.Errorf("CreateFolder() sent CREATE %d times, want once", creates)
	}
	mu.Unlock()

	// Nor is a read on a connection that was new: it would break again.
	mu.Lock()
	lists = 0
	mu.Unlock()
	if _, err := imap.NewClient(acc).Folders(t.Context()); err == nil {
		t.Error("Folders() on a new connection that broke succeeded")
	}
}
