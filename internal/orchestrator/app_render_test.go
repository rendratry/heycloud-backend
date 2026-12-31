package orchestrator

import (
	"strings"
	"testing"
)

func TestAppWithDatabase(t *testing.T) {
	s := Site{DeploymentID: 7, Template: "git_app", Port: 3000, RAMMB: 512, CPU: 0.5,
		Database: &Database{Engine: "mysql", Password: "PW", RootPassword: "ROOT", RAMMB: 1024, CPU: 1},
		Env:      []EnvVar{{"DB_HOST", "elsewhere"}, {"EVIL", "\"\n    privileged: true\n${HOME}"}}}
	compose, err := renderCompose(s)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`image: "hc-app-7"`, "pull_policy: never", `"PORT": "3000"`, `"DB_HOST": "elsewhere"`, `"DB_PASSWORD": "PW"`,
		`"DATABASE_URL": "mysql://app:PW@db:3306/app"`, `"EVIL": "\"\n    privileged: true\n$${HOME}"`, "innodb-buffer-pool-size=256M", "name: hc-db-7"} {
		if !strings.Contains(compose, want) {
			t.Errorf("missing %s", want)
		}
	}
	web, _, _ := strings.Cut(compose, "\n  db:")
	if strings.Contains(web, "ROOT") || strings.Contains(compose, "ports:") || strings.Contains(compose, "public:/usr") {
		t.Errorf("the application must not get the root password, a port or files:\n%s", compose)
	}
}

func TestUploadedApp(t *testing.T) {
	s := Site{DeploymentID: 8, Template: "zip_app", RepoOrImage: "toko.zip", Port: 8080, Env: []EnvVar{{"VITE_NAME", "Budi's $(reboot)"}}}
	compose, err := renderCompose(s)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`image: "hc-app-8"`, "pull_policy: never", "cap_drop: [ALL]"} {
		if !strings.Contains(compose, want) {
			t.Errorf("missing %s", want)
		}
	}
	if kind, repo := s.source(); kind != "build" || repo != "" {
		t.Errorf("the name of the ZIP must not reach git: %q %q", kind, repo)
	}
	if got := s.buildEnv(); got != "export VITE_NAME='Budi'\\''s $(reboot)'\n" {
		t.Errorf("unexpected build environment %q", got)
	}
}

func TestClientOutputIsMarked(t *testing.T) {
	var got []string
	log := output(func(level, message string, visible bool) {
		if visible {
			level += "!"
		}
		got = append(got, level+" "+message)
	})
	log("Container started")
	log("@client \x1b[31mbuild failed\x1b[0m")
	log("@client ")
	if strings.Join(got, "|") != "info Container started|output! build failed" {
		t.Fatalf("got %q", got)
	}
}

func TestEveryEngineRenders(t *testing.T) {
	for engine, want := range map[string]string{
		"mysql":      `"DATABASE_URL": "mysql://app:PW@db:3306/app"`,
		"mariadb":    `"DATABASE_URL": "mysql://app:PW@db:3306/app"`,
		"postgresql": `"DATABASE_URL": "postgresql://app:PW@db:5432/app"`,
		"valkey":     `"REDIS_URL": "redis://default:PW@db:6379/0"`,
	} {
		s := Site{DeploymentID: 7, Template: "git_app", Port: 3000, RAMMB: 512, CPU: 0.5,
			Database: &Database{Engine: engine, Password: "PW", RootPassword: "ROOT", RAMMB: 512, CPU: 1, LimitMB: 256}}
		compose, err := renderCompose(s)
		if err != nil {
			t.Fatal(err)
		}
		// node.sh reads the marker with sed, so it must be a line of its own.
		if !strings.Contains(compose, want) || !strings.Contains(compose, "\nx-database: "+engine+"\n") {
			t.Errorf("%s: missing %s in\n%s", engine, want, compose)
		}
		if engine == "valkey" && strings.Contains(compose, "DATABASE_URL") {
			t.Error("Valkey must not pose as the SQL database of a framework")
		}
	}
	if _, err := renderCompose(Site{Database: &Database{Engine: "oracle"}}); err == nil {
		t.Error("an unknown engine must fail")
	}
}

func TestLandingPageFromOwnCode(t *testing.T) {
	for template, want := range map[string]struct{ image, source, repo string }{
		"docker_site": {"acme/web:1", "image", ""},
		"git_site":    {"hc-app-9", "build", "acme/web:1"},
		"zip_site":    {"hc-app-9", "build", ""},
	} {
		s := Site{DeploymentID: 9, Template: template, RepoOrImage: "acme/web:1", Port: 8080}
		compose, err := renderCompose(s)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(compose, `image: "`+want.image+`"`) || !strings.Contains(compose, `"PORT": "8080"`) || strings.Contains(compose, "public:/usr") ||
			strings.Contains(compose, "pull_policy: never") != (want.source == "build") {
			t.Errorf("%s: unexpected\n%s", template, compose)
		}
		if source, repo := s.source(); source != want.source || repo != want.repo {
			t.Errorf("%s: got %q %q", template, source, repo)
		}
	}
}
