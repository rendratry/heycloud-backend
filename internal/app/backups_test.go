package app

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

const (
	appNode   = "203.0.113.20"
	otherNode = "203.0.113.10"
)

type backupEnv struct {
	*env
	admin, client *session
	id            int
	path          string // of the deployment, for the client
	console       string // of its backups
	db            *sql.DB
}

func newBackupEnv(t *testing.T) *backupEnv {
	e := newEnv(t)
	b := &backupEnv{env: e, admin: e.admin(), client: e.client("budi@example.com")}
	ids, inv := b.client.place(object{"package_id": 4, "database_package_id": 7, "app": backend("api-budi")})
	b.client.pay(inv)
	b.admin.awaitStatus(ids[0], "active")
	b.id, b.path, b.console = ids[0], fmt.Sprintf("/deployments/%d", ids[0]), fmt.Sprintf("/admin/backups/%d", ids[0])
	db, err := sql.Open("mysql", e.dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	b.db = db
	return b
}

func (b *backupEnv) sql(query string, args ...any) {
	b.t.Helper()
	if _, err := b.db.Exec(query, args...); err != nil {
		b.t.Fatal(err)
	}
}

// night runs everything the background workers would do.
func (b *backupEnv) night() {
	b.t.Helper()
	if err := b.app.Deployments.PlanBackups(b.t.Context()); err != nil {
		b.t.Fatal(err)
	}
	for found := true; found; {
		var err error
		if found, err = b.app.Deployments.RunNextBackup(b.t.Context()); err != nil {
			b.t.Fatal(err)
		}
	}
	// A worker may have taken the backup first.
	for range 100 {
		var busy int
		b.db.QueryRow(`SELECT COUNT(*) FROM backups WHERE status IN ('queued', 'running')`).Scan(&busy) //nolint:errcheck
		if busy == 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	b.t.Fatal("backups never finished")
}

// backups are those of the database.
func (b *backupEnv) backups() []object {
	b.t.Helper()
	return b.backupsOf("database")
}

func (b *backupEnv) backupsOf(content string) []object {
	b.t.Helper()
	out := []object{}
	for _, v := range b.client.want(200, "GET", b.path+"/backups", nil)["backups"].([]any) {
		if v.(object)["content"] == content {
			out = append(out, v.(object))
		}
	}
	return out
}

// row is the line of the console about the database or the files.
func (b *backupEnv) row(content string) object {
	b.t.Helper()
	_, out, text := b.admin.do("GET", "/admin/backups", nil)
	for _, v := range out["data"].([]any) {
		if v.(object)["content"] == content {
			return v.(object)
		}
	}
	b.t.Fatalf("no %s in %s", content, text)
	return nil
}

func (b *backupEnv) clientLogs() string {
	_, _, logs := b.client.do("GET", b.path+"/logs", nil)
	return logs
}

func TestDailyBackups(t *testing.T) {
	b := newBackupEnv(t)
	b.exec.setFailOnly("export@"+appNode, errors.New("dump died"))
	b.night()
	b.night() // a failure is not repeated at once
	if n := b.exec.count("export@" + appNode); n != 1 || len(b.backups()) != 0 {
		t.Fatalf("got %d exports and backups %v", n, b.backups())
	}
	row := b.row("database")
	if row["last_error"] != "dump died" || row["last_backup_at"] != nil || row["is_late"] != false {
		t.Fatalf("unexpected row %v", row)
	}
	if strings.Contains(b.clientLogs(), "dump died") {
		t.Fatal("clients must not see infrastructure errors")
	}

	b.exec.setFail(nil)
	b.sql(`UPDATE backups SET finished_at = finished_at - 1900000`)
	b.night()
	b.night()
	if n := b.exec.count("export@" + appNode); n != 2 || len(b.backups()) != 1 {
		t.Fatalf("one backup a day is enough, got %d exports", n)
	}
	if row = b.row("database"); row["last_error"] != "" || row["last_backup_at"] == nil || row["is_busy"] != false {
		t.Fatalf("unexpected row %v", row)
	}

	// The next day adds one. The last backup stays, however old it is.
	age := func(days int) {
		ms := days * 86_400_000
		b.age(ms)
	}
	age(1)
	b.night()
	if len(b.backups()) != 2 {
		t.Fatalf("got %v", b.backups())
	}
	b.sql(`UPDATE deployments SET status = 'suspended'`)
	age(20)
	if row = b.row("database"); row["is_late"] != false {
		t.Fatalf("a stopped database needs no new backup: %v", row)
	}
	b.night()
	if left := b.backups(); len(left) != 1 {
		t.Fatalf("got %v", left)
	}
	b.sql(`UPDATE deployments SET status = 'active'`)
	if s := b.admin.want(200, "GET", "/admin/backups/summary", nil); num(s["late"]) != 2 || num(s["databases"]) != 1 || s["enabled"] != true || num(s["size_bytes"]) == 0 {
		t.Fatalf("unexpected summary %v", s)
	}

	b.admin.want(202, "POST", b.console+"/run", nil)
	b.night()
	if got := b.backups(); len(got) != 2 {
		t.Fatalf("got %v", got)
	}
	if got := b.admin.want(200, "POST", "/admin/backups/check", nil); got["ok"] != true {
		t.Fatalf("got %v", got)
	}
}

// age makes everything about backups older.
func (b *backupEnv) age(ms int) {
	b.t.Helper()
	b.sql(`UPDATE backups SET created_at = created_at - ?, started_at = started_at - ?, finished_at = finished_at - ?, unchanged_at = unchanged_at - ?`, ms, ms, ms, ms)
}

func TestRestoreInPlace(t *testing.T) {
	b := newBackupEnv(t)
	b.exec.setData(appNode, "monday")
	b.night()
	monday := num(b.backups()[0]["id"])
	b.exec.setData(appNode, "tuesday")
	provisions := b.exec.count("provision@" + appNode)

	// Only the owner, and only backups of this database.
	b.env.client("sari@example.com").want(404, "POST", b.path+"/restore", object{"backup_id": monday})
	b.env.client("tono@example.com").want(404, "GET", b.path+"/backups", nil)
	b.client.want(404, "POST", b.path+"/restore", object{"backup_id": 999})
	b.client.want(422, "POST", b.path+"/restore", object{"backup_id": monday, "without_copy": true})

	restore := func() {
		t.Helper()
		if d := b.client.want(202, "POST", b.path+"/restore", object{"backup_id": monday}); d["status"] != "queued" && d["status"] != "provisioning" {
			t.Fatalf("unexpected deployment %v", d)
		}
	}
	restore()
	b.admin.awaitStatus(b.id, "active")
	if got := b.exec.getData(appNode); got != "monday" {
		t.Fatalf("the database holds %q", got)
	}
	if b.exec.count("provision@"+appNode) != provisions || b.exec.count("restart@"+appNode) != 1 {
		t.Fatal("a running backend must be started again, not built again")
	}
	copies := b.backups()
	if len(copies) != 2 || copies[0]["kind"] != "before_restore" {
		t.Fatalf("the replaced data must be kept: %v", copies)
	}
	// Which undoes the restore.
	b.client.want(202, "POST", b.path+"/restore", object{"backup_id": copies[0]["id"]})
	b.admin.awaitStatus(b.id, "active")
	if got := b.exec.getData(appNode); got != "tuesday" {
		t.Fatalf("the database holds %q", got)
	}

	// Without a copy of the current data nothing is replaced.
	b.exec.setFailOnly("export@"+appNode, errors.New("dump died"))
	restore()
	b.admin.awaitStatus(b.id, "active")
	if got := b.exec.getData(appNode); got != "tuesday" || !strings.Contains(b.clientLogs(), "Data Anda tidak berubah") {
		t.Fatalf("the database holds %q: %s", got, b.clientLogs())
	}
	b.client.want(202, "POST", b.path+"/redeploy", nil)
	b.admin.awaitStatus(b.id, "active")
	if got := b.exec.getData(appNode); got != "tuesday" {
		t.Fatal("a cancelled restore must not come back")
	}
	// Staff can go ahead when the current data cannot be read.
	b.admin.want(202, "POST", b.console+"/restore", object{"backup_id": monday, "without_copy": true})
	b.admin.awaitStatus(b.id, "active")
	if got := b.exec.getData(appNode); got != "monday" {
		t.Fatalf("the database holds %q", got)
	}
}

func TestInterruptedImportIsRepeated(t *testing.T) {
	b := newBackupEnv(t)
	b.exec.setData(appNode, "monday")
	b.night()
	exports := b.exec.count("export@" + appNode)
	b.exec.setFailOnly("import@"+appNode, errors.New("connection lost"))
	b.client.want(202, "POST", b.path+"/restore", object{"backup_id": b.backups()[0]["id"]})
	b.admin.awaitStatus(b.id, "failed")
	b.exec.setData(appNode, "half")

	// The incomplete data is never saved as a backup, and every way back to a
	// running backend finishes the restore first.
	b.sql(`UPDATE backups SET created_at = created_at - 86400000`)
	b.night()
	b.admin.want(202, "POST", b.console+"/run", nil) // of the files
	b.night()
	b.exec.setFail(nil)
	b.client.want(202, "POST", b.path+"/redeploy", nil)
	b.admin.awaitStatus(b.id, "active")
	if got := b.exec.getData(appNode); got != "monday" {
		t.Fatalf("the database holds %q", got)
	}
	if n := b.exec.count("export@" + appNode); n != exports+1 {
		t.Fatalf("got %d exports, want only the copy before the restore", n-exports)
	}
}

func TestRestoreOnAnotherNode(t *testing.T) {
	b := newBackupEnv(t)
	b.exec.setData(appNode, "monday")
	b.night()
	restore := object{"backup_id": b.backups()[0]["id"], "node_id": 1}
	slots := b.admin.slots(1)

	// The old server is gone.
	b.exec.setFailOnly("export@"+appNode, errors.New("connect: no route to host"))
	b.admin.want(202, "POST", b.console+"/restore", restore)
	if d := b.admin.awaitStatus(b.id, "failed"); d["node_ip"] != otherNode || d["previous_node_id"] == nil {
		t.Fatalf("unexpected deployment %v", d)
	}
	if b.exec.count("import@"+otherNode) != 0 {
		t.Fatal("the current data must be saved first unless staff skips it")
	}
	restore["without_copy"] = true
	b.admin.want(202, "POST", b.console+"/restore", restore)
	d := b.admin.awaitStatus(b.id, "active")
	if d["node_ip"] != otherNode || b.exec.getData(otherNode) != "monday" || b.admin.slots(1) != slots+1 {
		t.Fatalf("unexpected deployment %v", d)
	}
	if b.exec.lastSite().MoveDatabaseFrom != nil {
		t.Fatal("the lost server must not be asked for its data")
	}
	b.exec.setFail(nil)
	imports := b.exec.count("import@" + otherNode)
	b.client.want(202, "POST", b.path+"/redeploy", nil)
	b.admin.awaitStatus(b.id, "active")
	if b.exec.count("import@"+otherNode) != imports {
		t.Fatal("a finished restore must not be repeated")
	}

	// Going back to the server that still has the data cancels the restore.
	b.exec.setFailOnly("import@"+appNode, errors.New("docker is down"))
	b.exec.setData(otherNode, "tuesday")
	b.admin.want(202, "POST", b.console+"/restore", object{"backup_id": restore["backup_id"], "node_id": 2})
	b.admin.awaitStatus(b.id, "failed")
	b.exec.setFail(nil)
	b.admin.want(200, "PUT", fmt.Sprintf("/admin/deployments/%d/node", b.id), object{"node_id": 1})
	b.admin.want(202, "POST", fmt.Sprintf("/admin/deployments/%d/provision", b.id), nil)
	b.admin.awaitStatus(b.id, "active")
	if got := b.exec.getData(otherNode); got != "tuesday" {
		t.Fatalf("the database holds %q", got)
	}
}

func TestBackupsWithoutStorage(t *testing.T) {
	e := newEnvWith(t, func(a *App) { a.Deployments.Backups = nil })
	admin, client := e.admin(), e.client("budi@example.com")
	ids, inv := client.place(object{"package_id": 4, "database_package_id": 7, "app": backend("api-budi")})
	client.pay(inv)
	admin.awaitStatus(ids[0], "active")
	if got := e.anonymous().want(200, "GET", "/backup-policy", nil); got["enabled"] != false {
		t.Fatalf("the website must not promise backups: %v", got)
	}
	if got := client.want(200, "GET", fmt.Sprintf("/deployments/%d/backups", ids[0]), nil); got["enabled"] != false {
		t.Fatalf("got %v", got)
	}
	for _, path := range []string{"/run", "/restore"} {
		if got := admin.want(409, "POST", fmt.Sprintf("/admin/backups/%d", ids[0])+path, object{"backup_id": 1}); got["code"] != "backups_disabled" {
			t.Fatalf("got %v", got)
		}
	}
	admin.want(409, "POST", "/admin/backups/check", nil)
}
