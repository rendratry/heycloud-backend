package projectzip

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestDetect(t *testing.T) {
	manifest := func(rest string) file { return file{name: "package.json", content: "{" + rest + "}"} }
	for _, c := range []struct {
		kind  string
		want  string // part of the Dockerfile
		files []file
	}{
		{KindReact, "find dist build out", []file{manifest(`"scripts":{"dev":"vite","build":"vite build"},"dependencies":{"react":"19"}`), {name: "index.html"}}},
		{KindReact, "--openssl-legacy-provider", []file{manifest(`"scripts":{"start":"react-scripts start","build":"react-scripts build"},"dependencies":{"react":"17","react-scripts":"4.0.3"}`)}},
		{KindVue, "pnpm install", []file{manifest(`"scripts":{"build":"vue-tsc && vite build"},"dependencies":{"vue":"3"}`), {name: "pnpm-lock.yaml"}}},
		{KindAngular, "find dist ", []file{manifest(`"scripts":{"start":"ng serve","build":"ng build"},"dependencies":{"@angular/core":"20"}`)}},
		{KindNext, "CMD npm run start", []file{manifest(`"scripts":{"build":"next build","start":"next start"},"dependencies":{"next":"16","react":"19"}`)}},
		{KindNext, "find out ", []file{manifest(`"scripts":{"build":"next build","start":"next start"},"dependencies":{"next":"16"}`), {name: "next.config.mjs", content: `export default { output: "export" }`}}},
		{KindNuxt, ".output/server", []file{manifest(`"scripts":{"build":"nuxt build"},"devDependencies":{"nuxt":"4"}`)}},
		{KindNest, "CMD npm run start:prod", []file{manifest(`"scripts":{"build":"nest build","start":"nest start","start:prod":"node dist/main"},"dependencies":{"@nestjs/core":"11"}`)}},
		{KindNode, "node:20 AS build", []file{manifest(`"scripts":{"start":"node server.js"},"engines":{"node":"20.x"},"dependencies":{"express":"5","react":"19"}`)}},
		{KindNode, "CMD node index.js", []file{manifest(`"main":"./index.js"`), {name: "index.js"}}},
		{KindLaravel, "DocumentRoot /app/public", []file{{name: "artisan"}, {name: "composer.json", content: `{"require":{"php":"^8.2"}}`}, {name: "public/index.php"}, manifest(`"scripts":{"build":"vite build"}`)}},
		{KindLaravel, "ubuntu:26.04", []file{{name: "artisan"}, {name: "composer.json", content: `{"require":{"php":"^8.2"}}`},
			{name: "composer.lock", content: `{"packages":[{"require":{"php":">=8.4.1"}},{"require":{"php":"8.1 - 8.6"}}]}`}}},
		{KindCodeIgniter, "DocumentRoot /app\n", []file{{name: "index.php"}, {name: "system/core/CodeIgniter.php"}}},
		{KindPHP, "ubuntu:24.04", []file{{name: "index.php"}, {name: "index.html"}}},
		{KindDjango, "gunicorn toko.wsgi:application", []file{{name: "manage.py"}, {name: "requirements.txt"}, {name: "toko/wsgi.py"}}},
		{KindFastAPI, "uvicorn app.main:api ", []file{{name: "requirements.txt"}, {name: "app/main.py", content: "x = 1\napi: FastAPI = FastAPI(title='x')"}}},
		{KindFlask, "gunicorn 'shop:create_app()'", []file{{name: "requirements.txt"}, {name: "shop/__init__.py", content: "def create_app(config=None):"}}},
		{KindPython, "CMD python bot.py --web", []file{{name: "requirements.txt"}, {name: "bot.py"}, {name: "Procfile", content: "worker: x\nweb: python bot.py --web\n"}}},
		{KindGo, "/server ./cmd/api", []file{{name: "go.mod"}, {name: "cmd/api/main.go", content: "package main"}}},
		{KindJava, "gradle:8.10-jdk21", []file{{name: "build.gradle"}, {name: "gradle/wrapper/gradle-wrapper.properties", content: "distributionUrl=https\\://services.gradle.org/distributions/gradle-8.10-bin.zip"},
			{name: "gradle/wrapper/gradle-wrapper.jar", content: "PK\x03\x04"}}},
		{KindDotnet, "sdk:9.0", []file{{name: "Toko.csproj", content: "<TargetFramework>net9.0</TargetFramework>"}}},
	} {
		src := zipOf(t, c.files...)
		result, _, problems := check(t, src, nil)
		if problems != nil || result.Kind != c.kind {
			t.Errorf("%s: got %q, problems %v", c.kind, result.Kind, problems)
			continue
		}
		var entries []entry
		for _, f := range c.files {
			for _, z := range openZip(t, src) {
				if z.Name == f.name {
					entries = append(entries, entry{file: z, path: f.name})
				}
			}
		}
		if r, _ := detect(entries); !strings.Contains(r.dockerfile, c.want) {
			t.Errorf("%s: %q is missing in\n%s", c.kind, c.want, r.dockerfile)
		}
	}
}

func TestSeveralProjectsInOneZip(t *testing.T) {
	_, err := Check(context.Background(), zipOf(t, file{name: "toko/web/index.html"}, file{name: "toko/api/go.mod"}, file{name: "toko/api/main.go", content: "package main"}, file{name: "toko/docs/a.md"}), nil, io.Discard)
	if r, ok := err.(*Rejected); !ok || r.Problems[0] != (Problem{NoProject, "", "api, web"}) {
		t.Fatalf("got %v", err)
	}
}

func TestAllowsPHP(t *testing.T) {
	for constraint, want := range map[string][2]bool{ // PHP 8.3 and 8.5
		"":               {true, true},
		"^8.1":           {true, true},
		"~8.3.0":         {true, false},
		"~8.1.0||~8.5.0": {false, true},
		">=8.4.1":        {false, true},
		">=7.4 <8.4":     {true, false},
		"^7.4|^8.0":      {true, true},
		"8.1 - 8.4":      {true, false},
		"8.3.*":          {true, false},
		"^7.4":           {false, false},
	} {
		if got := [2]bool{allowsPHP(constraint, 3), allowsPHP(constraint, 5)}; got != want {
			t.Errorf("%q: got %v, want %v", constraint, got, want)
		}
	}
}

// The database add-on can be PostgreSQL, whose drivers have other names.
func TestStartScriptsFollowTheDatabaseEngine(t *testing.T) {
	for kind, print := range map[string]string{
		KindLaravel:     "$DB_CONNECTION $DB_DATABASE",
		KindCodeIgniter: "$database_default_DBDriver $database_default_database",
	} {
		drivers := map[string]string{"postgresql": "pgsql", "mysql": "mysql"}
		if kind == KindCodeIgniter {
			drivers = map[string]string{"postgresql": "Postgre", "mysql": "MySQLi"}
		}
		for scheme, driver := range drivers {
			dir := t.TempDir()
			for name, content := range map[string]string{"spark": "", ".env": "APP_KEY=x\ndatabase.default.hostname = localhost\n"} {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			cmd := exec.Command("sh", "-c", "php() { :; }; chown() { :; }\n"+phpStart[kind]+`echo "`+print+`"; cat .env`)
			cmd.Dir = dir
			cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "DB_NAME=shop", "DATABASE_URL=" + scheme + "://u:p@db/shop"}
			out, err := cmd.Output()
			if err != nil || !strings.HasPrefix(string(out), driver+" shop\n") {
				t.Errorf("%s with %s: %q %v", kind, scheme, out, err)
			}
			if kind == KindCodeIgniter && strings.Contains(string(out), "localhost") {
				t.Errorf("the database of the client's computer is still in .env")
			}
		}
	}
}

func TestDetectFrontend(t *testing.T) {
	manifest := func(rest string) []byte { return []byte("{" + rest + "}") }
	react := manifest(`"scripts":{"build":"vite build"},"dependencies":{"react":"19"}`)
	next := manifest(`"scripts":{"build":"next build","start":"next start"},"dependencies":{"next":"16"}`)
	for name, c := range map[string]struct {
		files       map[string][]byte
		kind        string
		needsServer bool
		dockerfile  string
	}{
		"static":         {map[string][]byte{"index.html": nil}, KindStatic, false, "FROM nginx"},
		"pages + tools":  {map[string][]byte{"index.html": nil, "package.json": manifest(`"devDependencies":{"prettier":"3"}`)}, KindStatic, false, "FROM nginx"},
		"react":          {map[string][]byte{"index.html": nil, "package.json": react, "bun.lock": nil}, KindReact, false, "bun install"},
		"next":           {map[string][]byte{"package.json": next}, KindNext, true, ""},
		"next export":    {map[string][]byte{"package.json": next, "next.config.ts": []byte(`output: 'export'`)}, KindNext, false, "find out"},
		"own dockerfile": {map[string][]byte{"package.json": next, "Dockerfile": nil}, KindDocker, false, ""},
		"php":            {map[string][]byte{"index.php": nil}, KindPHP, true, ""},
		"unknown":        {map[string][]byte{"README.md": nil}, "", true, ""},
	} {
		got, err := DetectFrontend(c.files)
		if err != nil || got.Kind != c.kind || got.NeedsServer != c.needsServer || !strings.Contains(got.Dockerfile, c.dockerfile) {
			t.Errorf("%s: got %+v, %v", name, got, err)
		}
	}
	if _, err := DetectFrontend(map[string][]byte{"package.json": manifest("")}); err == nil {
		t.Error("a project without any script must be refused")
	}
}
