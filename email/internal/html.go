package internal

import (
	"html/template"
	"io/fs"
	"strings"

	"maragu.dev/glue/model"
)

// renderHTML of the email at path in emails, inside the layout.html there, panicking on errors.
// It also replaces keywords given in the map.
// The preheader and the keywords are text, and are HTML-escaped where they go into the email, so
// neither can bring markup of its own into it. The email at path and the layout around it are markup
// already, and go in as they are.
// The body is substituted into the layout on its own first, since it is a template in its own right
// and its placeholders must still expand. Everything else then goes in a single [strings.Replacer]
// pass over the combined document, so a substituted value is never rescanned: a {{...}} sequence
// inside a preheader or keyword value arrives in the output as literal text, not as a placeholder of
// its own.
// Email preheader text should be between 40-130 characters long.
func renderHTML(emails fs.FS, path, preheader string, keywords model.Keywords) string {
	emailBody, err := fs.ReadFile(emails, path+".html")
	if err != nil {
		panic(err)
	}

	layout, err := fs.ReadFile(emails, "layout.html")
	if err != nil {
		panic(err)
	}

	email := strings.ReplaceAll(string(layout), "{{body}}", string(emailBody))

	oldnew := []string{"{{preheader}}", template.HTMLEscapeString(preheader)}
	for keyword, replacement := range keywords {
		oldnew = append(oldnew, "{{"+keyword+"}}", template.HTMLEscapeString(replacement))
	}

	return strings.NewReplacer(oldnew...).Replace(email)
}
