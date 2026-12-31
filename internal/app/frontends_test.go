package app

import (
	"fmt"
	"testing"
)

func ownSite(subdomain string, source object) object {
	return object{"site_name": "Toko Budi", "subdomain": subdomain, "source": source}
}

func TestLandingPageFromOwnCode(t *testing.T) {
	e := newEnv(t)
	admin, client := e.admin(), e.client("budi@example.com")
	git := object{"source_type": "git_app", "repo_or_image": "https://github.com/budi/toko", "container_port": 80}
	order := func(site object) object { return object{"package_id": 1, "billing_cycle": "monthly", "site": site} }

	both := ownSite("toko", git)
	both["template_id"] = 1
	client.want(422, "POST", "/orders", order(both))
	client.want(422, "POST", "/orders", order(object{"site_name": "Toko Budi", "subdomain": "toko"}))
	client.want(422, "POST", "/orders", order(ownSite("toko", object{"source_type": "git_app", "repo_or_image": "git@github.com:budi/toko", "container_port": 80})))

	ids, inv := client.place(order(ownSite("toko", git)))
	path := fmt.Sprintf("/deployments/%d", ids[0])
	client.want(200, "PUT", path+"/app", object{"source_type": "git_app", "repo_or_image": "https://github.com/budi/toko", "container_port": 80,
		"env": []object{{"key": "VITE_API", "value": "https://api"}}})
	client.pay(inv)
	d := admin.awaitStatus(ids[0], "active")
	if d["template_type"] != "git_site" || d["storage"] != nil || d["package_name"] != "Landing Page Kecil" || d["update"] == nil {
		t.Fatalf("unexpected landing page %v", d)
	}
	if got := e.exec.lastSite(); got.Template != "git_site" || got.Files != nil || got.RAMMB != 128 || len(got.Env) != 1 {
		t.Fatalf("unexpected site %+v", got)
	}
	settings := client.want(200, "GET", path+"/app", nil)
	if settings["source_type"] != "git_app" {
		t.Fatalf("unexpected settings %v", settings)
	}
	client.want(422, "PUT", path+"/app", object{"source_type": "git_app", "repo_or_image": "https://github.com/budi/toko", "container_port": 80,
		"env": []object{}, "storage_folders": []string{"uploads"}})
	// It is not a backend, so it cannot get a database, and it stores nothing.
	client.want(404, "POST", path+"/database", object{"package_id": 7, "billing_cycle": "monthly"})
	if got := client.want(200, "GET", path+"/storage", nil); got["blocked"] != "storage_unused" {
		t.Fatalf("unexpected storage %v", got)
	}

	client.want(200, "GET", path+"/update", nil)
	client.want(202, "POST", path+"/update", object{})
	client.awaitUpdate(path, "none")
	client.want(202, "POST", path+"/redeploy", nil)
	admin.awaitStatus(ids[0], "active")

	// Projects that run a server belong in a backend, also as a new version.
	server := client.upload(201, map[string]string{"package.json": `{"scripts":{"build":"next build","start":"next start"},"dependencies":{"next":"16"}}`})
	static := client.upload(201, map[string]string{"index.html": "x"})
	if server["needs_server"] != true || static["needs_server"] != false {
		t.Fatalf("unexpected uploads %v %v", server, static)
	}
	zip := func(upload object) object {
		return object{"source_type": "zip_app", "upload_id": upload["id"], "container_port": 80, "env": []object{}}
	}
	if got := client.want(422, "PUT", path+"/app", zip(server)); got["code"] != "needs_server" {
		t.Fatalf("unexpected answer %v", got)
	}
	client.want(200, "PUT", path+"/app", zip(static))
	client.awaitUpdate(path, "none")
	if got := client.want(422, "POST", path+"/update", object{"upload_id": server["id"]}); got["code"] != "needs_server" {
		t.Fatalf("unexpected answer %v", got)
	}
	if d := client.want(200, "GET", path, nil); d["template_type"] != "zip_site" {
		t.Fatalf("unexpected landing page %v", d)
	}
}

// Both parts of a bundle run code of the client, and still get their own limits.
func TestBundleWithOwnFrontend(t *testing.T) {
	e := newEnv(t)
	admin, client := e.admin(), e.client("budi@example.com")
	ids, inv := client.place(object{"package_id": 10, "app": backend("api-toko"),
		"site": ownSite("toko", object{"source_type": "docker_app", "repo_or_image": "nginx:alpine", "container_port": 80})})
	client.pay(inv)
	for _, id := range ids {
		admin.awaitStatus(id, "active")
	}
	upgrade := client.want(200, "POST", fmt.Sprintf("/deployments/%d/upgrade", ids[0]), object{"package_id": 11})
	client.pay(num(upgrade["id"]))
	for i, name := range []string{"Landing Page Sedang", "Backend Sedang"} {
		var got object
		for range 100 {
			if got = admin.awaitStatus(ids[i], "active"); got["package_name"] == name {
				break
			}
		}
		if got["package_name"] != name || (got["database"] == nil) != (i == 0) {
			t.Fatalf("unexpected service %v", got)
		}
	}
	kinds := admin.want(200, "GET", "/admin/analytics", nil)["order_kinds"].([]any)
	if len(kinds) != 1 || kinds[0].(object)["kind"] != "bundle" {
		t.Fatalf("the order must count as a bundle: %v", kinds)
	}
}
