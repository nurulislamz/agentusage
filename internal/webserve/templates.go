package webserve

import (
	"bytes"
	"embed"
	"html/template"
	"io"
)

//go:embed templates/*.tmpl
var templateFS embed.FS

type shellData struct {
	Filter     string
	ThemeSlug  string
	ThemeColor string
}

var pageTemplates = template.Must(template.New("agentusage").Funcs(templateFuncs).ParseFS(templateFS, "templates/*.tmpl"))

// executeTemplate renders into a buffer first so a template error never
// leaves a half-written response.
func executeTemplate(w io.Writer, name string, data any) error {
	var buf bytes.Buffer
	if err := pageTemplates.ExecuteTemplate(&buf, name, data); err != nil {
		return err
	}
	_, err := w.Write(buf.Bytes())
	return err
}
