package mailer

import (
	"bytes"
	"html/template"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAccountCreatedEmail(t *testing.T) {
	render := func(link string) string {
		tmpl, err := template.ParseFS(templateFS, "templates/base.html", "templates/account_created.html")
		require.NoError(t, err)
		var body bytes.Buffer
		require.NoError(t, tmpl.ExecuteTemplate(&body, "base", struct{ Email, Name, Link string }{"new@example.test", "New User", link}))
		return body.String()
	}

	withLink := render("https://example.test/reset-password?token=abc")
	require.Contains(t, withLink, `href="https://example.test/reset-password?token=abc"`)
	require.Contains(t, withLink, "valid for <strong>3 days</strong>")

	// A job queued before the link existed must not send a dead button.
	withoutLink := render("")
	require.NotContains(t, withoutLink, `href=""`)
	require.NotContains(t, withoutLink, "3 days")
	require.Contains(t, withoutLink, "/auth/forgot-password")
}
