package orchestrator

import (
	"bytes"
	"encoding/json"
	"fmt"
	htmltemplate "html/template"
	"text/template"

	"github.com/rendratry/heycloud-backend/deploy/templates"
)

var funcs = template.FuncMap{
	// JSON strings are valid YAML scalars, which rules out YAML injection.
	"quote": func(s string) (string, error) {
		b, err := json.Marshal(s)
		return string(b), err
	},
}

var (
	configTemplates = template.Must(template.New("").Funcs(funcs).ParseFS(templates.FS, "*.tmpl"))
	pageTemplates   = htmltemplate.Must(htmltemplate.ParseFS(templates.FS, "*.html"))
)

const (
	staticImage = "nginx:alpine"
	staticPort  = 80
)

func (s Site) image() string {
	if s.Template == "docker_app" {
		return s.RepoOrImage
	}
	return staticImage
}

func (s Site) port() int {
	if s.Template == "docker_app" {
		return s.Port
	}
	return staticPort
}

// subnet gives every site its own /28 inside 10.64.0.0/10. Docker's default
// address pools run out after about 30 networks.
func (s Site) subnet() string {
	n := uint32(10<<24|64<<16) + uint32(s.DeploymentID%(1<<18))<<4
	return fmt.Sprintf("%d.%d.%d.%d/28", n>>24, n>>16&255, n>>8&255, n&255)
}

func renderConfig(name string, data any) (string, error) {
	var b bytes.Buffer
	err := configTemplates.ExecuteTemplate(&b, name, data)
	return b.String(), err
}

func renderCompose(s Site) (string, error) {
	return renderConfig("site-compose.yml.tmpl", map[string]any{
		"ID": s.DeploymentID, "Image": s.image(), "Port": s.port(), "RAMMB": s.RAMMB, "CPU": fmt.Sprintf("%.2f", s.CPU),
		"Static": s.Template != "docker_app",
	})
}

func renderSiteCaddy(s Site, suspended bool) (string, error) {
	return renderConfig("site.caddy.tmpl", map[string]any{
		"ID": s.DeploymentID, "Hosts": s.Hosts, "Port": s.port(), "Suspended": suspended,
	})
}

// renderPage returns "" for templates whose content comes from elsewhere.
func renderPage(s Site) (string, error) {
	if s.Template != "company_profile" && s.Template != "product_catalog" {
		return "", nil
	}
	var b bytes.Buffer
	err := pageTemplates.ExecuteTemplate(&b, s.Template+".html", s)
	return b.String(), err
}
