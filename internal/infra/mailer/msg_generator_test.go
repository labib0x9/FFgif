package mailer

import (
	"strings"
	"testing"
)

// Email links must open frontend pages under the configured public URL,
// never the JSON API routes.
func TestEmailLinksPointAtFrontendPages(t *testing.T) {
	base := "https://app.example.com"
	cases := []struct {
		body, want, notWant string
	}{
		{verifyAccountBody(base, "tok"), `href="https://app.example.com/verify?token=tok"`, "/auth/verify"},
		{sendPasswordResetBody(base, "tok"), `href="https://app.example.com/reset-password?token=tok"`, "/auth/reset"},
		{sendShareBody(base, "tok"), `href="https://app.example.com/s?token=tok"`, "/s/tok"},
	}
	for _, c := range cases {
		if !strings.Contains(c.body, c.want) {
			t.Errorf("body lacks %s:\n%s", c.want, c.body)
		}
		if strings.Contains(c.body, c.notWant) {
			t.Errorf("body still links to %s", c.notWant)
		}
	}
}

func TestEmailLinkEscapesToken(t *testing.T) {
	body := sendShareBody("https://a", `x"&y`)
	if strings.Contains(body, `x"&y`) {
		t.Errorf("token not escaped: %s", body)
	}
}
