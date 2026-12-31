package mailer

import (
	"fmt"
	"html"
	"net/url"
)

// Links in emails open frontend pages, never API routes: the API answers
// GET /auth/verify, /auth/reset and /s/{token} with JSON.

func link(base, path, token string) string {
	return html.EscapeString(base + path + "?token=" + url.QueryEscape(token))
}

func verifyAccountBody(base, token string) string {
	return fmt.Sprintf(`
			<h1>Welcome To FFgif</h1>
            <p>Click the link below to verify your account.</p>
			<button>
            <a href="%s">Verify my account</a>
			</button>
            <p>This link expires in 30 minutes.</p>
        `, link(base, "/verify", token))
}

func sendPasswordResetBody(base, token string) string {
	return fmt.Sprintf(`
			<h1>FFgif Password Reset</h1>
            <p>Click the link below to reset your password.</p>
			<button>
            <a href="%s">reset password</a>
			</button>
            <p>This link expires in 15 minutes.</p>
        `, link(base, "/reset-password", token))
}

func sendShareBody(base, token string) string {
	return fmt.Sprintf(`
			<h1>FFgif Gif Share</h1>
            <p>Click the link below to download the shared GIF.</p>
			<button>
            <a href="%s">GIF</a>
			</button>
        `, link(base, "/s", token))
}
