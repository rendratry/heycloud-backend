package orchestrator

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"text/template"

	"github.com/rendratry/heycloud-backend/deploy/templates"
	"github.com/rendratry/heycloud-backend/internal/domain"
)

var funcs = template.FuncMap{
	// JSON strings are valid YAML scalars, which rules out YAML injection.
	// Compose would replace $NAME, so dollars are doubled.
	"quote": func(s string) (string, error) {
		b, err := json.Marshal(s)
		return strings.ReplaceAll(string(b), "$", "$$"), err
	},
}

var configTemplates = template.Must(template.New("").Funcs(funcs).ParseFS(templates.FS, "*.tmpl"))

const (
	staticImage = "nginx:alpine"
	staticPort  = 80
)

// isApp tells a client's own application from a website served by nginx.
func (s Site) isApp() bool {
	return s.Template == domain.TemplateDockerApp || s.Template == domain.TemplateGitApp
}

func (s Site) image() string {
	switch s.Template {
	case domain.TemplateDockerApp:
		return s.RepoOrImage
	case domain.TemplateGitApp:
		return "hc-app-" + id(s)
	default:
		return staticImage
	}
}

func (s Site) port() int {
	if s.isApp() {
		return s.Port
	}
	return staticPort
}

func (s Site) preparing() string {
	if s.isApp() {
		return "Menyiapkan aplikasi"
	}
	return "Menyiapkan berkas website"
}

// source tells node.sh how to prepare the site, and which repository to clone.
func (s Site) source() (kind, repo string) {
	switch s.Template {
	case domain.TemplateDockerApp:
		return "image", ""
	case domain.TemplateGitApp:
		return "build", s.RepoOrImage
	case domain.TemplateStaticSite:
		return "files", s.RepoOrImage
	default:
		return "files", ""
	}
}

// environment lets the client's own variables replace the database ones, for
// applications that expect other values.
func (s Site) environment() []EnvVar {
	vars := map[string]string{}
	if d := s.Database; d != nil {
		port := strconv.Itoa(domain.DatabasePort)
		vars["DB_HOST"], vars["DB_PORT"], vars["DB_NAME"] = domain.DatabaseHost, port, domain.DatabaseName
		vars["DB_USER"], vars["DB_PASSWORD"] = domain.DatabaseUser, d.Password
		vars["DATABASE_URL"] = DatabaseURL(d.Password)
	}
	for _, v := range s.Env {
		vars[v.Key] = v.Value
	}
	vars["PORT"] = strconv.Itoa(s.port())
	out := []EnvVar{}
	for _, k := range slices.Sorted(maps.Keys(vars)) {
		out = append(out, EnvVar{k, vars[k]})
	}
	return out
}

func DatabaseURL(password string) string {
	return fmt.Sprintf("mysql://%s:%s@%s:%d/%s", domain.DatabaseUser, password, domain.DatabaseHost, domain.DatabasePort, domain.DatabaseName)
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
	cpu := func(n float64) string { return fmt.Sprintf("%.2f", n) }
	data := map[string]any{
		"ID": s.DeploymentID, "Image": s.image(), "RAMMB": s.RAMMB, "CPU": cpu(s.CPU), "Env": s.environment(),
		"Static": !s.isApp(), "Built": s.Template == domain.TemplateGitApp,
	}
	if d := s.Database; d != nil {
		data["Database"] = map[string]any{
			"Host": domain.DatabaseHost, "Name": domain.DatabaseName, "User": domain.DatabaseUser, "Password": d.Password, "RootPassword": d.RootPassword,
			"RAMMB": d.RAMMB, "CPU": cpu(d.CPU), "BufferMB": max(d.RAMMB/4, 64),
		}
	}
	return renderConfig("site-compose.yml.tmpl", data)
}

func renderSiteCaddy(s Site, suspended bool) (string, error) {
	return renderConfig("site.caddy.tmpl", map[string]any{
		"ID": s.DeploymentID, "Hosts": s.Hosts, "Port": s.port(), "Suspended": suspended,
	})
}
