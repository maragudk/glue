package compose_test

import (
	"os"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/glue/email/internal/compose"
	"maragu.dev/glue/model"
)

func TestHTML(t *testing.T) {
	emails := os.DirFS("../../emails")

	// The keywords and the preheader go in, and the layout and the email under them stay markup, or
	// every email would arrive as a page of angle brackets.
	t.Run("replaces keywords in the email and leaves its markup alone", func(t *testing.T) {
		body := compose.HTML(emails, "generic", "Hey there.", model.Keywords{"title": "Hello", "content": "World"})

		is.True(t, strings.Contains(body, "<h1>Hello</h1>"), "title keyword was not replaced")
		is.True(t, strings.Contains(body, "<p>World</p>"), "content keyword was not replaced")
		is.True(t, strings.Contains(body, `<span class="preheader">Hey there.</span>`), "preheader was not replaced")
		is.True(t, strings.HasPrefix(body, "<!DOCTYPE html"), "email is not inside the layout")
	})

	// The preheader and the keywords are both text a sender hands over, and both are escaped where
	// they go into the email, so neither can bring markup of its own into it.
	substituted := []struct {
		name      string
		preheader string
		keywords  model.Keywords
		expected  string
	}{
		{
			name:      "escapes the preheader",
			preheader: `<script>alert("hi")</script>`,
			expected:  `<span class="preheader">&lt;script&gt;alert(&#34;hi&#34;)&lt;/script&gt;</span>`,
		},
		{
			name:      "escapes a keyword",
			preheader: "Hey there.",
			keywords:  model.Keywords{"title": `<script>alert("hi")</script>`},
			expected:  `<h1>&lt;script&gt;alert(&#34;hi&#34;)&lt;/script&gt;</h1>`,
		},
	}

	for _, test := range substituted {
		t.Run(test.name, func(t *testing.T) {
			body := compose.HTML(emails, "generic", test.preheader, test.keywords)

			is.True(t, strings.Contains(body, test.expected), "substituted text was not escaped")
			is.True(t, !strings.Contains(body, "<script>"), "substituted text brought markup into the email")
		})
	}

	// Substituted values are data, not templates: a {{...}} sequence inside one must arrive in the
	// output literally, never expanded, regardless of which other keyword happens to be substituted
	// first.
	t.Run("does not reprocess a {{...}} sequence in a substituted value as a template", func(t *testing.T) {
		body := compose.HTML(emails, "generic", "See {{appName}} for more", model.Keywords{
			"appName": "Appy",
			"title":   "About {{content}}",
			"content": "About {{title}}",
		})

		is.True(t, strings.Contains(body, `<span class="preheader">See {{appName}} for more</span>`), "preheader placeholder was expanded")
		is.True(t, strings.Contains(body, "<h1>About {{content}}</h1>"), "title keyword placeholder was expanded")
		is.True(t, strings.Contains(body, "<p>About {{title}}</p>"), "content keyword placeholder was expanded")
	})

	// Map iteration order is randomised per run, so a substitution order bug would show up as flaky
	// output rather than a hard failure. Repeating the render catches that instead of relying on luck.
	t.Run("renders identically every time, regardless of keyword map order", func(t *testing.T) {
		keywords := model.Keywords{
			"title":   "About {{content}}",
			"content": "About {{title}}",
		}

		first := compose.HTML(emails, "generic", "Hey there.", keywords)
		is.True(t, strings.Contains(first, "<h1>About {{content}}</h1>"), "title keyword placeholder was expanded")
		is.True(t, strings.Contains(first, "<p>About {{title}}</p>"), "content keyword placeholder was expanded")

		for range 25 {
			is.Equal(t, first, compose.HTML(emails, "generic", "Hey there.", keywords))
		}
	})

	// The body is a template in its own right, so its placeholders expand like the layout's do.
	t.Run("replaces keywords in the email body as well as in the layout", func(t *testing.T) {
		body := compose.HTML(emails, "new-email-notification", "Hey there.", model.Keywords{
			"appName": "Appy",
			"baseURL": "http://localhost:1234",
			"name":    "You",
		})

		is.True(t, strings.Contains(body, "<h1>Hi You!</h1>"), "name keyword was not replaced")
		is.True(t, strings.Contains(body, ">Appy</a>"), "appName keyword was not replaced")
		is.True(t, strings.Contains(body, `<a href="http://localhost:1234" class="f-fallback">`), "baseURL keyword was not replaced in the layout")
	})

	t.Run("panics on a template that does not exist", func(t *testing.T) {
		defer func() {
			is.True(t, recover() != nil, "HTML did not panic")
		}()

		compose.HTML(emails, "does-not-exist", "", nil)
	})
}
