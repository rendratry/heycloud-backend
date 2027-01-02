package orchestrator

import (
	"bytes"
	"encoding/base64"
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

// ownCode tells the client's own code from a page that we serve with nginx.
func (s Site) ownCode() bool { return domain.SourceOf(s.Template) != "" }

// isApp tells a backend from a website.
func (s Site) isApp() bool { return domain.IsAppType(s.Template) }

func (s Site) built() bool {
	source := domain.SourceOf(s.Template)
	return source == domain.TemplateGitApp || source == domain.TemplateZipApp
}

// isDatabase tells a database without a backend from everything with a website.
func (s Site) isDatabase() bool { return s.Template == domain.TemplateDatabase }

func (s Site) image() string {
	switch domain.SourceOf(s.Template) {
	case domain.TemplateDockerApp:
		return s.RepoOrImage
	case domain.TemplateGitApp, domain.TemplateZipApp:
		return "hc-app-" + id(s)
	default:
		return staticImage
	}
}

func (s Site) port() int {
	if s.ownCode() {
		return s.Port
	}
	return staticPort
}

func (s Site) preparing() string {
	if s.isDatabase() {
		return "Menyiapkan database"
	}
	if s.isApp() {
		return "Menyiapkan aplikasi"
	}
	if s.ownCode() {
		return "Menyiapkan website"
	}
	return "Menyiapkan berkas website"
}

func (s Site) building() string {
	what, from := "website", "repositori Git"
	if s.isApp() {
		what = "aplikasi"
	}
	if domain.SourceOf(s.Template) == domain.TemplateZipApp {
		from = "berkas ZIP"
	}
	return "Membangun " + what + " dari " + from
}

// source tells node.sh how to prepare the site, and which repository to clone.
func (s Site) source() (kind, repo string) {
	switch domain.SourceOf(s.Template) {
	case domain.TemplateDockerApp:
		return "image", ""
	case domain.TemplateGitApp:
		return "build", s.repository()
	case domain.TemplateZipApp:
		return "build", "" // already unpacked
	}
	if s.Template == domain.TemplateStaticSite {
		return "files", s.RepoOrImage
	}
	return "files", ""
}

// repository is the address to clone. node.sh reads the branch after the "#",
// which no address contains.
func (s Site) repository() string {
	if s.Branch == "" {
		return s.RepoOrImage
	}
	return s.RepoOrImage + "#" + s.Branch
}

// gitEnv lets git read a private repository. As configuration in environment
// variables the token is never on a command line or in .git/config, and only
// goes to GitHub.
func gitEnv(token string) string {
	login := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + token))
	return "GIT_CONFIG_COUNT=1\nGIT_CONFIG_KEY_0=http.https://github.com/.extraHeader\nGIT_CONFIG_VALUE_0=Authorization: Basic " + login + "\n"
}

// environment lets the client's own variables replace the database ones, for
// applications that expect other values.
func (s Site) environment() []EnvVar {
	vars := map[string]string{}
	if d := s.Database; d != nil {
		for _, v := range domain.NewDatabaseLogin(d.Engine, d.Password).Env {
			vars[v.Key] = v.Value
		}
	}
	for _, v := range s.Env {
		vars[v.Key] = v.Value
	}
	if s.Files != nil && vars["STORAGE_DIR"] == "" {
		vars["STORAGE_DIR"] = domain.StorageDir
	}
	vars["PORT"] = strconv.Itoa(s.port())
	out := []EnvVar{}
	for _, k := range slices.Sorted(maps.Keys(vars)) {
		out = append(out, EnvVar{k, vars[k]})
	}
	return out
}

// buildEnv is a shell script with the client's own variables. Frontends copy
// some of them into their pages while they are built.
func (s Site) buildEnv() string {
	var b strings.Builder
	for _, v := range s.Env {
		b.WriteString("export " + v.Key + "=" + shellQuote(v.Value) + "\n")
	}
	return b.String()
}

// engines holds the server image and its data folder. A new major version
// cannot read the files of an old one, so existing databases need a dump and
// restore before the tag of MariaDB or PostgreSQL changes.
var engines = map[string]struct{ image, dataDir string }{
	domain.EngineMySQL:      {"mysql:8.4", "/var/lib/mysql"},
	domain.EngineMariaDB:    {"mariadb:11.8", "/var/lib/mysql"},
	domain.EnginePostgreSQL: {"postgres:18", "/var/lib/postgresql"},
	domain.EngineValkey:     {"valkey/valkey:9", "/data"},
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
		"Standalone": s.isDatabase(), "Static": !s.ownCode(), "Built": s.built(),
	}
	if d := s.Database; d != nil {
		engine, known := engines[d.Engine]
		if !known {
			return "", fmt.Errorf("unknown database engine %q", d.Engine)
		}
		login := domain.NewDatabaseLogin(d.Engine, d.Password)
		tlsUser, publicPort := "", 0
		if d.Public != nil {
			tlsUser, publicPort = tlsUsers[d.Engine], d.Public.Port
		}
		data["Database"] = map[string]any{
			"TLSUser": tlsUser, "PublicPort": publicPort,
			"Engine": d.Engine, "Image": engine.image, "DataDir": engine.dataDir,
			"Host": login.Host, "Name": login.Name, "User": login.User, "Password": d.Password, "RootPassword": d.RootPassword,
			"RAMMB": d.RAMMB, "CPU": cpu(d.CPU), "BufferMB": max(d.RAMMB/4, 64), "MaxMemoryMB": d.LimitMB,
		}
	}
	return renderConfig("site-compose.yml.tmpl", data)
}

func renderSiteCaddy(s Site, suspended bool) (string, error) {
	return renderConfig("site.caddy.tmpl", map[string]any{
		"ID": s.DeploymentID, "Hosts": s.Hosts, "Port": s.port(), "Suspended": suspended, "RelayFrom": s.RelayFrom,
	})
}
