package orchestrator

import (
	"strings"
	"testing"
)

func TestAppWithDatabase(t *testing.T) {
	s := Site{DeploymentID: 7, Template: "git_app", Port: 3000, RAMMB: 512, CPU: 0.5,
		Database: &Database{Password: "PW", RootPassword: "ROOT", RAMMB: 1024, CPU: 1},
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
