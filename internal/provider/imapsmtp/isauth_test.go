package imapsmtp

import (
	"testing"

	"github.com/emersion/go-imap/v2"
)

func TestIsAuthErrorDistinguishesTransientThrottling(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{
			name: "unavailable response code",
			err:  &imap.Error{Type: imap.StatusResponseTypeNo, Code: imap.ResponseCodeUnavailable, Text: "System busy, try again later"},
			want: false,
		},
		{
			name: "too many connections throttling",
			err:  &imap.Error{Type: imap.StatusResponseTypeNo, Text: "Too many connections from this IP"},
			want: false,
		},
		{
			name: "rate limit text",
			err:  &imap.Error{Type: imap.StatusResponseTypeNo, Text: "Login frequency limit exceeded"},
			want: false,
		},
		{
			name: "overquota code",
			err:  &imap.Error{Type: imap.StatusResponseTypeNo, Code: imap.ResponseCodeOverQuota, Text: "Mailbox over quota"},
			want: false,
		},
		{
			name: "authentication failed code",
			err:  &imap.Error{Type: imap.StatusResponseTypeNo, Code: imap.ResponseCodeAuthenticationFailed, Text: "Invalid credentials"},
			want: true,
		},
		{
			name: "invalid password text",
			err:  &imap.Error{Type: imap.StatusResponseTypeNo, Text: "LOGIN failed: invalid password"},
			want: true,
		},
		{
			name: "netease unsafe login / auth code error",
			err:  &imap.Error{Type: imap.StatusResponseTypeNo, Text: "Unsafe Login. Please contact kefu@188.com for help"},
			want: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isAuthError(tc.err); got != tc.want {
				t.Fatalf("isAuthError(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}
