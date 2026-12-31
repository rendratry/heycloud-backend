// Package templates embeds the files rendered onto VPS nodes.
package templates

import "embed"

//go:embed *.tmpl *.html *.sh
var FS embed.FS
