package imap_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/laraveltest"

	imap "github.com/orhan17/laravel-imap-go"
)

func TestTheDefaultsAreThePHPPackages(t *testing.T) {
	client := laraveltest.New(t, laravel.Options{Packages: []laravel.Package{imap.New()}})
	cfg := imap.From(client.Context()).Config()

	want := imap.Config{
		Default: "default",
		Accounts: map[string]imap.Account{"default": {
			Host:       "localhost",
			Port:       993,
			Encryption: imap.SSL,
			Timeout:    30 * time.Second,
		}},
		Order:     imap.Ascending,
		FetchBody: true,
	}
	if !reflect.DeepEqual(cfg, want) {
		t.Errorf("Config() =\n%+v\nwant\n%+v", cfg, want)
	}
}

func TestTheEnvironmentConfiguresTheDefaultAccount(t *testing.T) {
	client := laraveltest.New(t, laravel.Options{Packages: []laravel.Package{imap.New()}}, laraveltest.Env(map[string]string{
		"IMAP_HOST":           "imap.gmail.com",
		"IMAP_PORT":           "143",
		"IMAP_ENCRYPTION":     "STARTTLS",
		"IMAP_VALIDATE_CERT":  "false",
		"IMAP_USERNAME":       "taylor@gmail.com",
		"IMAP_PASSWORD":       "app-password",
		"IMAP_AUTHENTICATION": "oauth",
		"IMAP_TIMEOUT":        "12",
	}))

	got := imap.From(client.Context()).Config().Accounts["default"]
	want := imap.Account{Host: "imap.gmail.com", Port: 143, Encryption: imap.StartTLS, SkipCertValidation: true, Username: "taylor@gmail.com", Password: "app-password", Authentication: imap.OAuth, Timeout: 12 * time.Second}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the default account = %+v, want %+v", got, want)
	}
}

func TestNamedAccountsTakeTheDefaultAccountsValuesTheyDontSet(t *testing.T) {
	client := laraveltest.New(t, laravel.Options{Packages: []laravel.Package{imap.New()}}, laraveltest.Env(map[string]string{
		"IMAP_DEFAULT_ACCOUNT":    "support-desk",
		"IMAP_ACCOUNTS":           "support-desk, billing,default",
		"IMAP_HOST":               "mail.example.com",
		"IMAP_USERNAME":           "taylor@example.com",
		"IMAP_PASSWORD":           "default-password",
		"IMAP_SUPPORT_DESK_HOST":  "imap.gmail.com",
		"IMAP_SUPPORT_DESK_PORT":  "143",
		"IMAP_BILLING_USERNAME":   "billing@example.com",
		"IMAP_BILLING_ENCRYPTION": "false",
		// The default account reads IMAP_HOST, not IMAP_DEFAULT_HOST.
		"IMAP_DEFAULT_HOST": "elsewhere.example.com",
	}))
	p := imap.From(client.Context())
	cfg := p.Config()

	if cfg.Accounts["default"].Host != "mail.example.com" {
		t.Errorf("the default account's host = %q", cfg.Accounts["default"].Host)
	}
	if cfg.Default != "support-desk" || len(cfg.Accounts) != 3 {
		t.Fatalf("Config() = %+v, want three accounts with support-desk as the default", cfg)
	}
	support := cfg.Accounts["support-desk"]
	// On a host of its own, it doesn't take the default account's
	// username and password.
	if support.Host != "imap.gmail.com" || support.Port != 143 || support.Username != "" || support.Password != "" {
		t.Errorf("support-desk = %+v", support)
	}
	billing := cfg.Accounts["billing"]
	if billing.Host != "mail.example.com" || billing.Port != 993 || billing.Username != "billing@example.com" || billing.Password != "default-password" || billing.Encryption != imap.NoTLS {
		t.Errorf("billing = %+v", billing)
	}

	c, err := p.Account("")
	if err != nil || c.Name() != "support-desk" {
		t.Errorf(`Account("") = %v, %v, want the support-desk account`, c, err)
	}
	c, err = p.Account("billing")
	if err != nil || c.Name() != "billing" {
		t.Errorf(`Account("billing") = %v, %v`, c, err)
	}
	if _, err := p.Account("sales"); !errors.Is(err, imap.ErrUnknownAccount) || !strings.Contains(err.Error(), `"sales"`) {
		t.Errorf(`Account("sales") error = %v, want ErrUnknownAccount naming it`, err)
	}
}

func TestTheConfigureFunctionsRunAfterTheEnvironment(t *testing.T) {
	pkg := imap.New(func(cfg *imap.Config) {
		// Without a port or an encryption, an account takes 993 and SSL.
		cfg.Accounts["work"] = imap.Account{Host: "imap.work.test"}
		cfg.Default = "work"
		cfg.Order = imap.Descending
		cfg.MarkAsRead = true
		cfg.FetchBody = false
	})
	client := laraveltest.New(t, laravel.Options{Packages: []laravel.Package{pkg}}, laraveltest.Env(map[string]string{"IMAP_DEFAULT_ACCOUNT": "default"}))
	cfg := imap.From(client.Context()).Config()

	if cfg.Default != "work" || cfg.Order != imap.Descending || !cfg.MarkAsRead || cfg.FetchBody {
		t.Errorf("Config() = %+v", cfg)
	}

	// Config returns a copy, so the package keeps its accounts.
	delete(cfg.Accounts, "work")
	if _, err := imap.From(client.Context()).Account("work"); err != nil {
		t.Errorf("changing the returned config changed the package's: %v", err)
	}
}

func TestBadSettingsStopTheApplication(t *testing.T) {
	cases := []struct {
		name string
		env  map[string]string
		pkg  *imap.IMAP
		want string
	}{
		{"encryption", map[string]string{"IMAP_ENCRYPTION": "ssl3"}, imap.New(), "IMAP_ENCRYPTION"},
		{"named encryption", map[string]string{"IMAP_ACCOUNTS": "gmail", "IMAP_GMAIL_ENCRYPTION": "maybe"}, imap.New(), "IMAP_GMAIL_ENCRYPTION"},
		{"port", map[string]string{"IMAP_PORT": "99999"}, imap.New(), "IMAP_PORT"},
		{"port zero", map[string]string{"IMAP_PORT": "0"}, imap.New(), "IMAP_PORT"},
		{"word port", map[string]string{"IMAP_PORT": "imap"}, imap.New(), "IMAP_PORT"},
		{"authentication", map[string]string{"IMAP_AUTHENTICATION": "kerberos"}, imap.New(), "IMAP_AUTHENTICATION"},
		{"timeout", map[string]string{"IMAP_TIMEOUT": "0"}, imap.New(), "IMAP_TIMEOUT"},
		{"default account", map[string]string{"IMAP_DEFAULT_ACCOUNT": "gmail"}, imap.New(), `the default account "gmail" isn't one of the accounts (default)`},
		{"code encryption", nil, imap.New(func(cfg *imap.Config) {
			cfg.Accounts["default"] = imap.Account{Host: "x", Encryption: "ssl3"}
		}), `the account "default": the encryption "ssl3"`},
		{"code authentication", nil, imap.New(func(cfg *imap.Config) {
			cfg.Accounts["x"] = imap.Account{Host: "x", Authentication: "ntlm"}
		}), `the account "x": the authentication "ntlm"`},
		{"code port", nil, imap.New(func(cfg *imap.Config) {
			cfg.Accounts["x"] = imap.Account{Host: "x", Port: 70000}
		}), `the account "x": the port 70000`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := laravel.New(laravel.Options{
				Config:   laraveltest.Config(),
				Env:      config.NewEnv(tc.env),
				Packages: []laravel.Package{tc.pkg},
			})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("laravel.New() error = %v, want one about %s", err, tc.want)
			}
		})
	}
}

func TestEncryptionAndAuthenticationAcceptThePHPPackagesValues(t *testing.T) {
	for value, want := range map[string]imap.Encryption{"ssl": imap.SSL, "tls": imap.TLS, " StartTLS ": imap.StartTLS, "notls": imap.NoTLS, "false": imap.NoTLS, "none": imap.NoTLS} {
		client := laraveltest.New(t, laravel.Options{Packages: []laravel.Package{imap.New()}}, laraveltest.Env(map[string]string{"IMAP_ENCRYPTION": value}))
		if got := imap.From(client.Context()).Config().Accounts["default"].Encryption; got != want {
			t.Errorf("IMAP_ENCRYPTION=%q gives %q, want %q", value, got, want)
		}
	}
	for value, want := range map[string]imap.Authentication{"null": imap.PasswordAuth, "password": imap.PasswordAuth, "login": imap.PasswordAuth, "OAUTH": imap.OAuth, "xoauth2": imap.OAuth} {
		client := laraveltest.New(t, laravel.Options{Packages: []laravel.Package{imap.New()}}, laraveltest.Env(map[string]string{"IMAP_AUTHENTICATION": value}))
		if got := imap.From(client.Context()).Config().Accounts["default"].Authentication; got != want {
			t.Errorf("IMAP_AUTHENTICATION=%q gives %q, want %q", value, got, want)
		}
	}
}

func TestAnAccountNeverPrintsItsPassword(t *testing.T) {
	acc := imap.Account{Host: "imap.example.com", Port: 993, Username: "taylor", Password: password}

	for _, format := range []string{"%v", "%+v", "%#v", "%s"} {
		out := fmt.Sprintf(format, acc)
		if strings.Contains(out, password) || !strings.Contains(out, "[redacted]") || !strings.Contains(out, "imap.example.com") {
			t.Errorf("Sprintf(%q) = %s", format, out)
		}
	}
	if out := fmt.Sprintf("%v", imap.Account{Host: "h"}); strings.Contains(out, "[redacted]") {
		t.Errorf("an account without a password prints %s", out)
	}
	cfg := imap.Config{Accounts: map[string]imap.Account{"default": acc}}
	if out := fmt.Sprintf("%+v", cfg); strings.Contains(out, password) {
		t.Errorf("a config prints the password: %s", out)
	}

	var logs bytes.Buffer
	slog.New(slog.NewJSONHandler(&logs, nil)).Info("connecting", "account", acc)
	if strings.Contains(logs.String(), password) || !strings.Contains(logs.String(), `"host":"imap.example.com"`) {
		t.Errorf("slog logs %s", logs.String())
	}

	encoded, err := json.Marshal(acc)
	if err != nil || strings.Contains(string(encoded), password) {
		t.Errorf("json.Marshal() = %s, %v", encoded, err)
	}
}
