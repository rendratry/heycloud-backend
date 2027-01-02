package app

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func (b *backupEnv) storage() object {
	b.t.Helper()
	return b.client.want(200, "GET", b.path, nil)["storage"].(object)
}

func TestFilesOfABackend(t *testing.T) {
	b := newBackupEnv(t)
	site := b.exec.lastSite()
	if site.Files == nil || site.Files.LimitMB != 1024 || !slices.Contains(site.Files.Folders, "+/data") || !slices.Contains(site.Files.Folders, "?storage/app") {
		t.Fatalf("unexpected files %+v", site.Files)
	}
	if got := b.storage(); num(got["limit_mb"]) != 1024 || len(got["folders"].([]any)) != 1 || got["checked_at"] == nil {
		t.Fatalf("the folders must show right after the deployment: %v", got)
	}

	// A page has photos, but no files to keep.
	ids, inv := b.client.place(object{"package_id": 1, "site": object{"site_name": "Toko", "subdomain": "toko-budi", "template_id": 1}})
	b.client.pay(inv)
	if d := b.admin.awaitStatus(ids[0], "active"); num(d["storage"].(object)["limit_mb"]) != 1024 || b.exec.lastSite().Files != nil {
		t.Fatalf("unexpected deployment %v", d)
	}

	app := func(folders ...string) object {
		return object{"source_type": "docker_app", "repo_or_image": "acme/api:2", "container_port": 3000, "env": []object{}, "storage_folders": folders}
	}
	for _, folder := range []string{"../x", "/etc/nginx", "/app", "a//b", "a b", "/", "x/../../y", "$HOME", "/var/www/html"} {
		if got := b.client.want(422, "PUT", b.path+"/app", app(folder)); got["code"] != "invalid_folder" {
			t.Fatalf("%s: got %v", folder, got)
		}
	}
	if got := b.client.want(200, "PUT", b.path+"/app", app(" public/images/ ", "/var/lib/app", "public/images", ""))["storage_folders"]; fmt.Sprint(got) != "[public/images /var/lib/app]" {
		t.Fatalf("got %v", got)
	}
	// The settings arrive through an update, with the application still active.
	b.client.awaitUpdate(b.path, "none")
	if folders := b.exec.lastSite().Files.Folders; !slices.Contains(folders, "+public/images") || !slices.Contains(folders, "+/var/lib/app") {
		t.Fatalf("got %v", folders)
	}

	// One warning when it is nearly full, not one per check.
	b.exec.mu.Lock()
	b.exec.filesMB = 1000
	b.exec.mu.Unlock()
	for range 2 {
		if err := b.app.Deployments.CheckFiles(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if n := strings.Count(b.clientLogs(), "hampir penuh"); n != 1 || num(b.storage()["used_mb"]) != 1000 {
		t.Fatalf("got %d warnings and %v", n, b.storage())
	}
}

func TestFilesOfAnUploadedFrontend(t *testing.T) {
	e := newEnv(t)
	admin, budi := e.admin(), e.client("budi@example.com")
	order := func(name string, files map[string]string) {
		t.Helper()
		app := backend(name)
		app["source_type"], app["repo_or_image"], app["upload_id"] = "zip_app", "", budi.upload(201, files)["id"]
		ids, inv := budi.place(object{"package_id": 4, "app": app})
		budi.pay(inv)
		admin.awaitStatus(ids[0], "active")
	}
	order("statis", map[string]string{"index.html": "x"})
	if e.exec.lastSite().Files != nil {
		t.Fatal("finished pages have nothing to keep")
	}
	order("toko", map[string]string{"artisan": "x", "composer.json": "{}", "public/index.php": "<?php"})
	if f := e.exec.lastSite().Files; f == nil || !slices.Contains(f.Folders, "+storage/app") {
		t.Fatalf("Laravel saves uploads in storage/app: %+v", f)
	}
}

func TestFilesMoveWithTheBackend(t *testing.T) {
	b := newBackupEnv(t)
	b.exec.setFiles(appNode, "photos")
	// Live moves are in TestLiveMove. This one repairs a broken service.
	b.exec.setFail(errors.New("connection lost"))
	b.admin.want(202, "POST", b.staff()+"/provision", nil)
	b.admin.awaitStatus(b.id, "failed")
	b.exec.setFailOnly("move-files@"+appNode, errors.New("connection lost"))
	b.admin.want(200, "PUT", fmt.Sprintf("/admin/deployments/%d/node", b.id), object{"node_id": 1})
	b.admin.want(202, "POST", b.staff()+"/provision", nil)
	b.admin.awaitStatus(b.id, "failed")
	b.exec.setFail(nil)
	b.admin.want(202, "POST", fmt.Sprintf("/admin/deployments/%d/provision", b.id), nil)
	b.admin.awaitStatus(b.id, "active")
	if got := b.exec.getFiles(otherNode); got != "photos" {
		t.Fatalf("the new node has %q", got)
	}
	// From now on the application writes to the new copy.
	b.exec.setFiles(otherNode, "more photos")
	b.client.want(202, "POST", b.path+"/redeploy", nil)
	b.admin.awaitStatus(b.id, "active")
	if got := b.exec.getFiles(otherNode); got != "more photos" {
		t.Fatalf("the new node has %q", got)
	}
}

func TestBackupsOfFiles(t *testing.T) {
	const day = 86_400_000
	b := newBackupEnv(t)
	b.exec.setFiles(appNode, "monday")
	b.night()
	monday := b.backupsOf("files")
	if len(monday) != 1 {
		t.Fatalf("got %v", monday)
	}

	// Files that stay the same are not stored again, and are not late.
	for range 10 {
		b.age(day)
		b.night()
		b.night()
	}
	same := b.backupsOf("files")
	if len(same) != 1 || same[0]["unchanged_at"] == nil || b.exec.count("export-files@"+appNode) != 1 {
		t.Fatalf("got %v and %d exports", same, b.exec.count("export-files@"+appNode))
	}
	if row := b.row("files"); row["is_late"] != false {
		t.Fatalf("got %v", row)
	}

	// The last state before a change stays for a week, although it was stored
	// longer ago.
	b.age(day)
	b.exec.setFiles(appNode, "tuesday")
	b.night()
	if got := b.backupsOf("files"); len(got) != 2 {
		t.Fatalf("got %v", got)
	}

	exports, imports := b.exec.count("export@"+appNode), b.exec.count("import@"+appNode)
	b.exec.setFiles(appNode, "broken")
	b.client.want(202, "POST", b.path+"/restore", object{"backup_id": monday[0]["id"]})
	b.admin.awaitStatus(b.id, "active")
	if got := b.exec.getFiles(appNode); got != "monday" || b.exec.count("restart@"+appNode) != 1 {
		t.Fatalf("the files are %q: %s", got, b.clientLogs())
	}
	if b.exec.count("export@"+appNode) != exports || b.exec.count("import@"+appNode) != imports {
		t.Fatal("the database must not be touched")
	}
	if got := b.backupsOf("files"); len(got) != 3 || got[0]["kind"] != "before_restore" {
		t.Fatalf("got %v", got)
	}

	for range 8 {
		b.age(day)
		b.night()
	}
	if got := b.backupsOf("files"); len(got) != 1 {
		t.Fatalf("only the latest stays after a week: %v", got)
	}
	if s := b.admin.want(200, "GET", "/admin/backups/summary", nil); num(s["files"]) != 1 || num(s["databases"]) != 1 || num(s["files_retention_days"]) != 7 {
		t.Fatalf("got %v", s)
	}
}

// When a server is lost, one restore brings back everything it held.
func TestLostServerRestoresDatabaseAndFiles(t *testing.T) {
	for _, first := range []string{"database", "files"} {
		t.Run(first, func(t *testing.T) {
			b := newBackupEnv(t)
			b.exec.setData(appNode, "orders")
			b.exec.setFiles(appNode, "photos")
			b.night()
			for _, call := range []string{"move-files@", "export@", "export-files@"} {
				if b.exec.count(call+appNode) > 1 {
					t.Fatal("unexpected calls")
				}
			}
			b.exec.setFailOnly("move-files@"+appNode, errors.New("no route to host"))
			b.admin.want(202, "POST", b.console+"/restore", object{"backup_id": b.backupsOf(first)[0]["id"], "node_id": 1, "without_copy": true})
			b.admin.awaitStatus(b.id, "active")
			if b.exec.getData(otherNode) != "orders" || b.exec.getFiles(otherNode) != "photos" {
				t.Fatalf("got %q and %q", b.exec.getData(otherNode), b.exec.getFiles(otherNode))
			}
			if s := b.exec.lastSite(); s.MoveDatabaseFrom != nil || s.MoveFilesFrom != nil {
				t.Fatal("the lost server must not be asked for its data")
			}
		})
	}

	t.Run("no backup of files", func(t *testing.T) {
		b := newBackupEnv(t)
		b.exec.setFailOnly("export-files@"+appNode, errors.New("tar died"))
		b.night()
		b.admin.want(202, "POST", b.console+"/restore", object{"backup_id": b.backups()[0]["id"], "node_id": 1, "without_copy": true})
		b.admin.awaitStatus(b.id, "active")
	})
	t.Run("no backup of the database", func(t *testing.T) {
		b := newBackupEnv(t)
		b.exec.setFailOnly("export@"+appNode, errors.New("dump died"))
		b.night()
		if got := b.admin.want(409, "POST", b.console+"/restore", object{"backup_id": b.backupsOf("files")[0]["id"], "node_id": 1, "without_copy": true}); got["code"] != "no_backup" {
			t.Fatalf("got %v", got)
		}
	})
}
