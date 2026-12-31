package app

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/rendratry/heycloud-backend/internal/orchestrator"
)

func (s *session) awaitUpdate(path, state string) object {
	s.t.Helper()
	var d object
	for range 300 {
		d = s.want(200, "GET", path, nil)
		if d["update"].(object)["state"] == state {
			return d
		}
		time.Sleep(10 * time.Millisecond)
	}
	s.t.Fatalf("the update did not become %s: %v", state, d["update"])
	return nil
}

func TestUpdateApp(t *testing.T) {
	e := newEnv(t)
	admin, client, other := e.admin(), e.client("budi@example.com"), e.client("sari@example.com")
	ids, inv := client.place(object{"package_id": 4, "app": backend("api-budi")})
	path := fmt.Sprintf("/deployments/%d", ids[0])
	client.want(409, "POST", path+"/update", object{})
	client.pay(inv)
	admin.awaitStatus(ids[0], "active")
	d := admin.want(200, "GET", "/admin"+path, nil)
	node := fmt.Sprintf("@%v", d["node_ip"])

	// Looking for a new version changes nothing.
	e.exec.versions = orchestrator.Versions{Current: "sha256:a", Latest: "sha256:a"}
	if got := client.want(200, "GET", path+"/update", nil); got["available"] != false {
		t.Fatalf("unexpected check %v", got)
	}
	e.exec.versions.Latest = "sha256:b"
	if got := client.want(200, "GET", path+"/update", nil); got["available"] != true || got["latest_version"] != "sha256:b" {
		t.Fatalf("unexpected check %v", got)
	}
	e.exec.setFail(&orchestrator.ClientError{Message: "Image tidak ada"})
	if got := client.want(409, "GET", path+"/update", nil); got["code"] != "source_unavailable" {
		t.Fatalf("unexpected check %v", got)
	}
	e.exec.setFail(nil)
	other.want(404, "GET", path+"/update", nil)
	other.want(404, "POST", path+"/update", object{})
	if e.exec.count("update"+node) != 0 {
		t.Fatal("a check must not update")
	}

	// The service stays active, and nothing else touches it meanwhile.
	e.exec.updates = make(chan error)
	if d := client.want(202, "POST", path+"/update", object{}); d["status"] != "active" {
		t.Fatalf("unexpected deployment %v", d)
	}
	if d := client.awaitUpdate(path, "running"); d["status"] != "active" || d["live_url"] == nil {
		t.Fatalf("the application must stay online: %v", d)
	}
	for _, call := range [][2]string{{"POST", path + "/update"}, {"POST", path + "/redeploy"}, {"POST", "/admin" + path + "/restart"}} {
		who := client
		if strings.HasPrefix(call[1], "/admin") {
			who = admin
		}
		if got := who.want(409, call[0], call[1], object{}); got["code"] != "update_running" {
			t.Fatalf("%v: unexpected answer %v", call, got)
		}
	}
	settings := object{"source_type": "docker_app", "repo_or_image": "acme/api:2", "container_port": 3000, "env": []object{}}
	client.want(409, "PUT", path+"/app", settings)

	// A failure keeps the old version and says why.
	e.exec.updates <- &orchestrator.ClientError{Message: "Versi baru rusak"}
	d = client.awaitUpdate(path, "failed")
	if d["status"] != "active" || d["update"].(object)["error"] != "Versi baru rusak" {
		t.Fatalf("unexpected deployment %v", d)
	}
	// Changed settings go the same way, and a success clears the error.
	client.want(200, "PUT", path+"/app", settings)
	client.awaitUpdate(path, "running")
	for range 300 { // the state is saved just before the node hears of it
		if e.exec.count("update"+node) == 2 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := e.exec.lastSite().RepoOrImage; got != "acme/api:2" {
		t.Fatalf("got image %q", got)
	}

	if e.exec.lastSite().Files == nil {
		t.Fatal("an update must keep the files of the application")
	}

	// A suspension waits for the update instead of racing it.
	admin.want(202, "POST", "/admin"+path+"/suspend", nil)
	e.exec.updates <- nil
	admin.awaitStatus(ids[0], "suspended")
	if d := client.want(200, "GET", path, nil)["update"].(object); d["state"] != "none" || d["error"] != nil {
		t.Fatalf("unexpected update %v", d)
	}
	client.want(409, "POST", path+"/update", object{})
	if n := e.exec.count("provision" + node); n != 1 {
		t.Fatalf("got %d installations, want only the first", n)
	}
}

func TestUpdateFromZip(t *testing.T) {
	e := newEnv(t)
	admin, client := e.admin(), e.client("budi@example.com")
	first := client.upload(201, map[string]string{"index.html": "1"})
	app := backend("api-budi")
	app["source_type"], app["repo_or_image"], app["upload_id"] = "zip_app", "", first["id"]
	ids, inv := client.place(object{"package_id": 4, "app": app})
	client.pay(inv)
	admin.awaitStatus(ids[0], "active")
	path := fmt.Sprintf("/deployments/%d", ids[0])

	if got := client.want(409, "GET", path+"/update", nil); got["code"] != "no_update_check" {
		t.Fatalf("unexpected answer %v", got)
	}
	client.want(422, "POST", path+"/update", object{})
	foreign := e.client("sari@example.com").upload(201, map[string]string{"index.html": "x"})
	client.want(409, "POST", path+"/update", object{"upload_id": foreign["id"]})

	inUse := func() any { return client.want(200, "GET", path+"/app", nil)["upload_id"] }
	// A broken version does not replace the project that runs.
	e.exec.updates = make(chan error)
	for _, result := range []error{&orchestrator.ClientError{Message: "rusak"}, nil} {
		second := client.upload(201, map[string]string{"index.html": "2"})
		client.want(202, "POST", path+"/update", object{"upload_id": second["id"]})
		client.awaitUpdate(path, "running")
		client.upload(201, map[string]string{"index.html": "3"})
		if got := inUse(); got != first["id"] {
			t.Fatalf("upload %v is in use before the switch", got)
		}
		e.exec.updates <- result
		if result != nil {
			client.awaitUpdate(path, "failed")
			if got := inUse(); got != first["id"] {
				t.Fatalf("upload %v is in use after a failure", got)
			}
			continue
		}
		client.awaitUpdate(path, "none")
		if got := inUse(); got != second["id"] {
			t.Fatalf("upload %v is in use, want the new one", got)
		}
	}
}
