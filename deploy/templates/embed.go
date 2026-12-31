// Package templates embeds the files rendered onto VPS nodes.
package templates

import "embed"

//go:embed *.tmpl *.sh *.yml
var FS embed.FS
