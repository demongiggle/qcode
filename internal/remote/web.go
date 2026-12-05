package remote

import (
	_ "embed"
	"html/template"
)

type remotePage struct {
	BasePath     string
	AuthRequired bool
}

//go:embed assets/index.html
var indexHTML string

//go:embed assets/app.css
var appCSS string

//go:embed assets/app.js
var appJS string

// The assets come from the binary. Inline them in the existing page response
// so the client can start with the same base path and content security policy.
var indexTemplate = template.Must(template.New("remote").Funcs(template.FuncMap{
	"embeddedStyle":  func() template.CSS { return template.CSS(appCSS) },
	"embeddedScript": func() template.JS { return template.JS(appJS) },
}).Parse(indexHTML))
