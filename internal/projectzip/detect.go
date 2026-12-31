package projectzip

import (
	"bytes"
	"encoding/json"
	"path"
	"regexp"
	"slices"
	"strings"
)

const (
	// KindDocker brings its own Dockerfile. All other kinds get one from us.
	KindDocker = "dockerfile"

	KindStatic = "static"

	KindReact     = "react"
	KindVue       = "vue"
	KindAngular   = "angular"
	KindSvelte    = "svelte"
	KindAstro     = "astro"
	KindGatsby    = "gatsby"
	KindVite      = "vite"
	KindNext      = "nextjs"
	KindNuxt      = "nuxt"
	KindSvelteKit = "sveltekit"
	KindNest      = "nestjs"
	KindNode      = "node"

	KindLaravel     = "laravel"
	KindSymfony     = "symfony"
	KindCodeIgniter = "codeigniter"
	KindPHP         = "php"

	KindDjango  = "django"
	KindFastAPI = "fastapi"
	KindFlask   = "flask"
	KindPython  = "python"

	KindGo     = "go"
	KindJava   = "java"
	KindDotnet = "dotnet"

	dockerfile = "Dockerfile"
)

// ownPort lists kinds whose code decides which port to listen on. For the
// others our Dockerfile makes the server listen on PORT.
var ownPort = []string{KindDocker, KindNest, KindNode, KindPython, KindGo}

// ManagesPort tells whether a project listens on PORT without its help.
func ManagesPort(kind string) bool { return !slices.Contains(ownPort, kind) }

// project is the part of the ZIP that detection looks at.
type project struct {
	files map[string]entry
}

func (p project) has(name string) bool { _, found := p.files[name]; return found }

// text returns "" for a missing or unreadable file. Check reports the latter.
func (p project) text(name string) string {
	e, found := p.files[name]
	if !found {
		return ""
	}
	content, _ := read(e)
	return string(bytes.TrimPrefix(content, []byte("\ufeff")))
}

func (p project) json(name string, dst any) bool {
	return json.Unmarshal([]byte(p.text(name)), dst) == nil
}

// match returns the names that fit a path.Match pattern, in order.
func (p project) match(pattern string) (names []string) {
	for name := range p.files {
		if ok, _ := path.Match(pattern, name); ok {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

// recipe is a detected project, with the Dockerfile it needs.
type recipe struct {
	kind       string
	dockerfile string
	// static projects end up as finished files, which nginx serves.
	static bool
}

func (r recipe) needsServer() bool { return !r.static && r.kind != KindDocker }

// Frontend is a project whose files are not in a ZIP.
type Frontend struct {
	Kind string
	// Dockerfile is empty for a project that brings its own.
	Dockerfile  string
	NeedsServer bool
}

// DetectFrontend looks at the files in the main folder of a project. Deeper
// ones only matter for backends. The kind is empty for an unknown project, and
// the error is *Rejected for one that does not say how to build it.
func DetectFrontend(files map[string][]byte) (Frontend, error) {
	p := project{map[string]entry{}}
	for name, content := range files {
		p.files[name] = entry{path: name, content: content}
	}
	r, err := p.detect()
	return Frontend{r.kind, r.dockerfile, r.needsServer()}, err
}

// detect looks for the files that every tech stack has in its main folder.
func detect(entries []entry) (recipe, error) {
	p := project{map[string]entry{}}
	for _, e := range entries {
		p.files[e.path] = e
	}
	if r, err := p.detect(); r.kind != "" || err != nil {
		return r, err
	}
	return recipe{}, reject(NoProject, "", strings.Join(subprojects(entries), ", "))
}

// subprojects names the folders that would work as a ZIP of their own, for
// clients who send their frontend and backend together.
func subprojects(entries []entry) (names []string) {
	folders := map[string][]entry{}
	for _, e := range entries {
		if folder, rest, nested := strings.Cut(e.path, "/"); nested {
			folders[folder] = append(folders[folder], entry{file: e.file, path: rest})
		}
	}
	for name, inside := range folders {
		p := project{map[string]entry{}}
		for _, e := range inside {
			p.files[e.path] = e
		}
		if r, _ := p.detect(); r.kind != "" {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names[:min(len(names), 5)]
}

// detect tries the stacks in an order that settles mixed projects: Laravel,
// Django and others often carry a package.json for their assets.
func (p project) detect() (recipe, error) {
	switch {
	case p.has(dockerfile):
		return recipe{kind: KindDocker}, nil
	case p.has("artisan"), p.has("composer.json"), p.has("index.php"), p.has("public/index.php"):
		return p.php(), nil
	case p.has("manage.py"), p.has("requirements.txt"), p.has("pyproject.toml"), p.has("Pipfile"):
		return p.python()
	case p.has("go.mod"):
		return p.golang()
	case p.has("pom.xml"), p.has("build.gradle"), p.has("build.gradle.kts"):
		return p.java(), nil
	case len(p.match("*.csproj")) > 0:
		return p.dotnet(), nil
	case p.has("package.json"):
		return p.javascript()
	case p.has("index.html"):
		return recipe{KindStatic, staticImage("."), true}, nil
	}
	return recipe{}, nil
}

// --- PHP ---------------------------------------------------------------------

func (p project) php() recipe {
	var composer struct {
		Require map[string]string `json:"require"`
	}
	p.json("composer.json", &composer)
	kind := KindPHP
	switch {
	case p.has("artisan"):
		kind = KindLaravel
	case composer.Require["symfony/framework-bundle"] != "":
		kind = KindSymfony
	case p.has("spark"), p.has("system/core/CodeIgniter.php"), composer.Require["codeigniter4/framework"] != "":
		kind = KindCodeIgniter
	}
	constraints := []string{composer.Require["php"]}
	var lock struct {
		Packages []struct {
			Require map[string]string `json:"require"`
		} `json:"packages"`
	}
	p.json("composer.lock", &lock)
	for _, dependency := range lock.Packages {
		constraints = append(constraints, dependency.Require["php"])
	}
	docroot := "/app"
	if p.has("public/index.php") {
		docroot = "/app/public"
	}
	var assets string
	if p.has("package.json") {
		if m := p.manifest(); m.Scripts["build"] != "" {
			assets = p.install(m)
		}
	}
	return recipe{kind: kind, dockerfile: phpImage(phpBase(constraints), docroot, assets, p.has("composer.json"), kind)}
}

// phpBase picks the Ubuntu release by the PHP version it brings.
func phpBase(constraints []string) string {
	refused := func(minor int) (n int) {
		for _, c := range constraints {
			if !allowsPHP(c, minor) {
				n++
			}
		}
		return n
	}
	if refused(5) < refused(3) {
		return "ubuntu:26.04" // PHP 8.5
	}
	return "ubuntu:24.04" // PHP 8.3
}

var versionRule = regexp.MustCompile(`(\^|~|>=|<=|!=|>|<|=)?\s*v?(\d+)(?:\.(\d+|\*))?(?:\.(\d+|\*))?`)

// allowsPHP reports whether a Composer constraint accepts some PHP 8.<minor>.
func allowsPHP(constraint string, minor int) bool {
	if strings.TrimSpace(constraint) == "" || strings.TrimSpace(constraint) == "*" {
		return true
	}
	for option := range strings.SplitSeq(strings.ReplaceAll(constraint, "||", "|"), "|") {
		// "8.1 - 8.5" means ">=8.1 <=8.5".
		if from, to, isRange := strings.Cut(option, " - "); isRange {
			option = ">=" + strings.TrimSpace(from) + " <=" + strings.TrimSpace(to)
		}
		fits := true
		have := 800 + minor
		for _, m := range versionRule.FindAllStringSubmatch(option, -1) {
			anyMinor := m[3] == "" || m[3] == "*"
			want := 100*number(m[2]) + number(m[3])
			switch m[1] {
			case ">=", ">":
				fits = fits && have >= want
			case "<":
				fits = fits && (have < want || have == want && number(m[4]) > 0)
			case "<=":
				fits = fits && have <= want
			case "^":
				fits = fits && have >= want && have/100 == want/100
			case "~":
				// ~8.1 allows 8.9, but ~8.1.0 only allows 8.1.
				fits = fits && have >= want && have/100 == want/100 && (m[4] == "" || have == want)
			case "!=":
			default:
				fits = fits && (have == want || anyMinor && have/100 == want/100)
			}
		}
		if fits {
			return true
		}
	}
	return false
}

func number(s string) (n int) {
	for _, r := range s {
		if r < '0' || r > '9' || n > 1000 {
			return 0
		}
		n = n*10 + int(r-'0')
	}
	return n
}

// --- Python --------------------------------------------------------------------

var (
	pythonVersion = regexp.MustCompile(`\b3\.(\d{1,2})\b`)
	pythonApp     = regexp.MustCompile(`(?m)^(\w+)\s*(?::[^=\n]+)?=\s*(?:\w+\.)?(FastAPI|Flask)\(`)
	flaskFactory  = regexp.MustCompile(`(?m)^def (create_app|make_app)\(`)
	moduleFile    = regexp.MustCompile(`^(?:[A-Za-z_]\w*/){0,2}[A-Za-z_]\w*\.py$`)
)

func (p project) python() (recipe, error) {
	version := "3.13"
	if m := pythonVersion.FindStringSubmatch(p.text(".python-version") + "\n" + p.text("runtime.txt")); m != nil {
		if minor := number(m[1]); minor >= 8 && minor <= 14 {
			version = "3." + m[1]
		}
	}
	install := "pip install --no-cache-dir -r requirements.txt"
	switch {
	case p.has("requirements.txt"):
	case p.has("uv.lock"):
		install = "pip install --no-cache-dir uv && uv export --no-dev --no-emit-project -o /tmp/requirements.txt && pip install --no-cache-dir -r /tmp/requirements.txt"
	case p.has("poetry.lock"):
		install = "pip install --no-cache-dir poetry && poetry config virtualenvs.create false && poetry install --no-root --only main"
	case p.has("Pipfile"):
		install = "pip install --no-cache-dir pipenv && pipenv install --system --skip-lock"
	case p.has("pyproject.toml"):
		install = "pip install --no-cache-dir ."
	default:
		install = "pip install --no-cache-dir django"
	}
	kind, start := p.pythonStart()
	if web := p.procfile(); web != "" {
		start = web
	}
	if start == "" {
		return recipe{}, reject(NoStartScript, "main.py", "")
	}
	return recipe{kind: kind, dockerfile: pythonImage(version, install, kind, start)}, nil
}

func (p project) pythonStart() (kind, start string) {
	module := func(file string) string {
		return strings.ReplaceAll(strings.TrimSuffix(file, ".py"), "/", ".")
	}
	if p.has("manage.py") {
		for _, file := range append(p.match("*/wsgi.py"), p.match("*/*/wsgi.py")...) {
			if moduleFile.MatchString(file) {
				return KindDjango, "gunicorn " + module(file) + ":application --bind 0.0.0.0:$PORT"
			}
		}
		return KindDjango, "python manage.py runserver 0.0.0.0:$PORT"
	}
	usual := []string{"main.py", "app.py", "app/main.py", "src/main.py", "wsgi.py", "server.py", "run.py", "api.py", "index.py", "app/__init__.py", "src/app.py"}
	files := append(usual, append(p.match("*.py"), p.match("*/*.py")...)...)
	factory := ""
	for _, file := range files {
		if !p.has(file) || !moduleFile.MatchString(file) {
			continue
		}
		name, code := strings.TrimSuffix(module(file), ".__init__"), p.text(file)
		if m := pythonApp.FindStringSubmatch(code); m != nil {
			if m[2] == "FastAPI" {
				return KindFastAPI, "uvicorn " + name + ":" + m[1] + " --host 0.0.0.0 --port $PORT --proxy-headers --forwarded-allow-ips='*'"
			}
			return KindFlask, "gunicorn " + name + ":" + m[1] + " --bind 0.0.0.0:$PORT"
		}
		if m := flaskFactory.FindStringSubmatch(code); m != nil && factory == "" {
			factory = "gunicorn '" + name + ":" + m[1] + "()' --bind 0.0.0.0:$PORT"
		}
	}
	if factory != "" {
		return KindFlask, factory
	}
	for _, file := range usual {
		if p.has(file) && !strings.HasSuffix(file, "__init__.py") {
			return KindPython, "python " + file
		}
	}
	return KindPython, ""
}

var procfileWeb = regexp.MustCompile(`(?m)^web:[ \t]*(\S[^\r\n]*)`)

// procfile returns the web command of a Heroku-style Procfile.
func (p project) procfile() string {
	if m := procfileWeb.FindStringSubmatch(p.text("Procfile")); m != nil {
		return strings.TrimSpace(m[1])
	}
	return ""
}

// --- Go, Java, .NET --------------------------------------------------------------

var (
	goMain        = regexp.MustCompile(`(?m)^package main\b`)
	javaVersion   = regexp.MustCompile(`(?:<(?:java\.version|maven\.compiler\.release|maven\.compiler\.source|release)>|languageVersion\s*=\s*JavaLanguageVersion\.of\(|sourceCompatibility\s*=\s*\D{0,24})(\d+)`)
	gradleVersion = regexp.MustCompile(`gradle-(\d+\.\d+)`)
	dotnetVersion = regexp.MustCompile(`<TargetFramework>net(\d+)\.0`)
)

func (p project) golang() (recipe, error) {
	for _, pattern := range []string{"*.go", "cmd/server/*.go", "cmd/api/*.go", "cmd/web/*.go", "cmd/*/*.go", "cmd/*.go"} {
		for _, file := range p.match(pattern) {
			if !strings.HasSuffix(file, "_test.go") && goMain.MatchString(p.text(file)) && plainName.MatchString(path.Dir(file)) {
				return recipe{kind: KindGo, dockerfile: goImage("./" + path.Dir(file))}, nil
			}
		}
	}
	return recipe{}, reject(NoStartScript, "main.go", "")
}

var plainName = regexp.MustCompile(`^[\w./-]+$`)

func (p project) java() recipe {
	settings := p.text("pom.xml") + p.text("build.gradle") + p.text("build.gradle.kts")
	jdk := "21"
	if m := javaVersion.FindStringSubmatch(settings); m != nil && number(m[1]) > 21 {
		jdk = "25"
	}
	if p.has("pom.xml") {
		return recipe{kind: KindJava, dockerfile: javaImage("maven:3-eclipse-temurin-"+jdk, "mvn -B -q -DskipTests package", "target", jdk)}
	}
	image := "gradle:jdk" + jdk
	if m := gradleVersion.FindStringSubmatch(p.text("gradle/wrapper/gradle-wrapper.properties")); m != nil {
		image = "gradle:" + m[1] + "-jdk" + jdk
	}
	return recipe{kind: KindJava, dockerfile: javaImage(image, "gradle --no-daemon -q assemble", "build/libs", jdk)}
}

func (p project) dotnet() recipe {
	file := p.match("*.csproj")[0]
	version := "10"
	if m := dotnetVersion.FindStringSubmatch(p.text(file)); m != nil {
		version = m[1]
	}
	return recipe{kind: KindDotnet, dockerfile: dotnetImage(version)}
}

// --- JavaScript --------------------------------------------------------------------

type manifest struct {
	Main            string            `json:"main"`
	Scripts         map[string]string `json:"scripts"`
	Dependencies    map[string]string `json:"dependencies"`
	DevDependencies map[string]string `json:"devDependencies"`
	Engines         map[string]string `json:"engines"`
}

func (m manifest) uses(name string) bool {
	return m.Dependencies[name] != "" || m.DevDependencies[name] != ""
}

func (p project) manifest() (m manifest) {
	p.json("package.json", &m)
	return m
}

var (
	nodeMajor = regexp.MustCompile(`^\s*v?(\d{2})(?:\.[\dx*]+){0,2}\s*$`)
	// devServer scripts serve files while developing. For production the built
	// files are served instead.
	devServer    = regexp.MustCompile(`^(?:cross-env\s+)?(?:\w+=\S+\s+)*(?:npx\s+)?(?:vite|react-scripts|react-app-rewired|craco|vue-cli-service|ng|astro|gatsby|webpack|webpack-dev-server|parcel|serve|svelte-kit|npm run (?:dev|serve))\b`)
	staticExport = regexp.MustCompile(`output\s*:\s*['"` + "`" + `]export['"` + "`" + `]`)
)

func (p project) nodeImage(m manifest) string {
	for _, wish := range []string{p.text(".nvmrc"), p.text(".node-version"), m.Engines["node"]} {
		if v := nodeMajor.FindStringSubmatch(wish); v != nil && number(v[1]) >= 14 {
			return "node:" + v[1]
		}
	}
	return "node:lts"
}

// install renders the first steps of every JavaScript build.
func (p project) install(m manifest) string {
	tool, command := "", "npm install --no-audit --no-fund"
	switch {
	case p.has("package-lock.json"):
		command = "npm ci --no-audit --no-fund || npm install --no-audit --no-fund"
	case p.has("pnpm-lock.yaml"):
		tool, command = "corepack", "pnpm install"
	case p.has("yarn.lock"):
		tool, command = "corepack", "yarn install"
	case p.has("bun.lock"), p.has("bun.lockb"):
		tool, command = "bun", "bun install"
	}
	legacy := strings.HasPrefix(strings.TrimLeft(m.Dependencies["react-scripts"], "^~"), "4.") || strings.HasPrefix(strings.TrimLeft(m.Dependencies["react-scripts"], "^~"), "3.") ||
		strings.HasPrefix(strings.TrimLeft(m.DevDependencies["@vue/cli-service"], "^~"), "4.")
	return nodeInstall(p.nodeImage(m), tool, command, legacy)
}

func (p project) javascript() (recipe, error) {
	m := p.manifest()
	install := p.install(m)
	server := func(kind, start string) (recipe, error) {
		return recipe{kind: kind, dockerfile: install + nodeServer(m.Scripts["build"] != "", start)}, nil
	}
	static := func(kind, folders string) (recipe, error) {
		return recipe{kind, install + builtSite(folders), true}, nil
	}
	start := ""
	for _, name := range []string{"start:prod", "start"} {
		if script := m.Scripts[name]; script != "" && start == "" && !devServer.MatchString(script) {
			start = "npm run " + name
		}
	}
	if web := p.procfile(); web != "" {
		start = web
	}
	switch {
	case m.uses("next"):
		config := ""
		for _, name := range p.match("next.config.*") {
			config += p.text(name)
		}
		if staticExport.MatchString(config) {
			return static(KindNext, "out")
		}
		if start == "" {
			start = "npx next start"
		}
		return server(KindNext, start)
	case m.uses("nuxt"):
		return server(KindNuxt, "node .output/server/index.mjs")
	case m.uses("@sveltejs/kit"):
		if m.uses("@sveltejs/adapter-static") {
			return static(KindSvelteKit, "build")
		}
		if m.uses("@sveltejs/adapter-node") {
			return server(KindSvelteKit, "node build")
		}
		return recipe{}, reject(NoStartScript, "package.json", "@sveltejs/adapter-node")
	case m.uses("astro"):
		if m.uses("@astrojs/node") {
			return server(KindAstro, "node dist/server/entry.mjs")
		}
		return static(KindAstro, "dist")
	case m.uses("@nestjs/core") && start != "":
		return server(KindNest, start)
	case start != "":
		return server(KindNode, start)
	case m.uses("gatsby"):
		return static(KindGatsby, "public")
	case m.uses("@angular/core"):
		return static(KindAngular, "dist")
	case m.Scripts["build"] != "":
		kind := KindVite
		switch {
		case m.uses("react"), m.uses("react-scripts"):
			kind = KindReact
		case m.uses("vue"):
			kind = KindVue
		case m.uses("svelte"):
			kind = KindSvelte
		}
		return static(kind, "dist build out")
	}
	for _, file := range []string{m.Main, "server.js", "index.js", "app.js", "src/index.js", "src/server.js"} {
		if file = path.Clean(file); p.has(file) && plainName.MatchString(file) {
			return server(KindNode, "node "+file)
		}
	}
	if p.has("index.html") {
		// Finished pages, whose package.json is only for tools.
		return recipe{KindStatic, staticImage("."), true}, nil
	}
	return recipe{}, reject(NoStartScript, "package.json", "")
}
