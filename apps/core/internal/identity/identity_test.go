package identity

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/problem"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/webapi"
)

// fieldsOf returns the fields that a refusal names.
func fieldsOf(err error) []string {
	fields := []string{}
	if p := (*problem.Error)(nil); errors.As(err, &p) {
		for _, e := range p.Details.Errors {
			fields = append(fields, e.Field)
		}
	}
	return fields
}

func TestEmailAddresses(t *testing.T) {
	local := strings.Repeat("a", 64)
	for typed, want := range map[string]string{
		"a@example.invalid":                    "a@example.invalid",
		" A.b+c@Example.Invalid\t":             "A.b+c@Example.Invalid",
		"":                                     "",
		"a":                                    "",
		"a@":                                   "",
		"a@b@c":                                "",
		"Name <a@example.invalid>":             "",
		"<a@example.invalid>":                  "",
		`"a b"@example.invalid`:                "",
		"a@example.invalid (comment)":          "",
		"a@example.invalid, b@example.com":     "",
		"a@example.invalid\r\nBcc: b@c.d":      "",
		"a@example.invalid\x00":                "",
		local + "@" + strings.Repeat("b", 189): local + "@" + strings.Repeat("b", 189), // 254 characters
		local + "@" + strings.Repeat("b", 190): "",
	} {
		var check problem.Check
		got := emailAddress(&check, "email", typed)
		if err := check.Err(); (err == nil) != (want != "") || (err == nil && got != want) {
			t.Errorf("%q: got %q, %v", typed, got, err)
		}
	}
}

func TestPasswordsNeedLengthAndNothingElse(t *testing.T) {
	for password, ok := range map[string]bool{
		"aaaaaaaaaaa":            false, // 11
		"aaaaaaaaaaaa":           true,
		"পাসওয়ার্ডপা":           true, // characters count, not bytes
		"tab\tand\nmore":         true,
		strings.Repeat("ß", 128): true,
		strings.Repeat("a", 129): false,
	} {
		var check problem.Check
		newPassword(&check, "password", password)
		if (check.Err() == nil) != ok {
			t.Errorf("%q: %v", password, check.Err())
		}
	}
}

// Nothing is asked of a throttle, a database or a queue, which this service does not have, before the form
// of a request is right. Every wrong field is named at once.
func TestTheFormIsCheckedFirst(t *testing.T) {
	s := New(Deps{
		Sessions: config.Sessions{Key: config.NewSecret("dev-only-session-key")},
		TOTPKeys: config.Keys{Version: 1, Current: config.NewSecret("dev-only-totp-key")},
	})
	ctx, c, long := t.Context(), webapi.Client{}, strings.Repeat("a", 300)
	set := func(v string) webapi.Field[string] { return webapi.Field[string]{Set: true, Value: &v} }
	list := func(v ...string) webapi.Field[[]string] { return webapi.Field[[]string]{Set: true, Value: &v} }
	null := webapi.Field[string]{Set: true}
	for _, test := range []struct {
		name   string
		run    func() error
		fields []string
	}{
		{"admit", func() error { return s.AdmitRegistration(ctx, c, "a") }, []string{"email"}},
		{"register", func() error { _, err := s.Register(ctx, c, nil, Registration{"a", "short", " "}); return err },
			[]string{"email", "password", "display_name"}},
		{"register, control characters", func() error {
			_, err := s.Register(ctx, c, nil, Registration{"a@example.invalid", "dev-only-password", "a\nb"})
			return err
		}, []string{"display_name"}},
		{"login", func() error { _, _, err := s.Login(ctx, c, Credentials{Email: "", Password: long}); return err }, []string{"email", "password"}},
		{"no code", func() error { _, _, err := s.CompleteLogin(ctx, c, Session{}, SecondFactor{}); return err }, []string{"code"}},
		{"two codes", func() error {
			_, _, err := s.CompleteLogin(ctx, c, Session{}, SecondFactor{Code: "123456", RecoveryCode: "a"})
			return err
		}, []string{"code"}},
		{"letters", func() error {
			_, _, err := s.CompleteLogin(ctx, c, Session{}, SecondFactor{Code: "12345a"})
			return err
		}, []string{"code"}},
		{"long recovery code", func() error {
			_, _, err := s.CompleteLogin(ctx, c, Session{}, SecondFactor{RecoveryCode: long})
			return err
		},
			[]string{"recovery_code"}},
		{"verify email", func() error { _, err := s.VerifyEmail(ctx, c, "", ""); return err }, []string{"token", "password"}},
		{"resend", func() error { _, err := s.ResendVerification(ctx, c, "a"); return err }, []string{"email"}},
		{"forgot", func() error { _, err := s.ForgotPassword(ctx, c, "a"); return err }, []string{"email"}},
		{"reset", func() error { _, err := s.ResetPassword(ctx, c, long, "short"); return err }, []string{"token", "new_password"}},
		{"change", func() error { _, err := s.ChangePassword(ctx, c, Session{}, "", "short"); return err }, []string{"current_password", "new_password"}},
		{"enroll", func() error { _, err := s.EnrollTOTP(ctx, c, Session{}, nil, ""); return err }, []string{"current_password"}},
		{"confirm", func() error { _, err := s.VerifyTOTP(ctx, c, Session{}, "1234567"); return err }, []string{"code"}},
		{"organization", func() error {
			_, err := s.UpdateOrganization(ctx, c, Session{}, [16]byte{}, OrganizationChange{Name: set(" "), Country: set("bd"), BillingEmail: set("a")})
			return err
		}, []string{"name", "country", "billing_email"}},
		{"organization without a name", func() error {
			_, err := s.UpdateOrganization(ctx, c, Session{}, [16]byte{}, OrganizationChange{Name: null})
			return err
		}, []string{"name"}},
		{"notifications", func() error {
			_, err := s.UpdateNotificationSettings(ctx, c, Session{}, [16]byte{}, NotificationChange{
				LowBalanceEnabled: webapi.Field[bool]{Set: true}, BillingEmails: list("a@example.invalid", "a", "A@example.invalid")})
			return err
		}, []string{"low_balance_enabled", "billing_emails[1]", "billing_emails[2]"}},
		{"too many addresses", func() error {
			_, err := s.UpdateNotificationSettings(ctx, c, Session{}, [16]byte{}, NotificationChange{BillingEmails: list(make([]string, 11)...)})
			return err
		}, []string{"billing_emails"}},
		{"no list", func() error {
			_, err := s.UpdateNotificationSettings(ctx, c, Session{}, [16]byte{}, NotificationChange{BillingEmails: webapi.Field[[]string]{Set: true}})
			return err
		}, []string{"billing_emails"}},
	} {
		if got := fieldsOf(test.run()); !slices.Equal(got, test.fields) {
			t.Errorf("%s: got %v, want %v", test.name, got, test.fields)
		}
	}
}
