package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/rendratry/heycloud-backend/migrations"
)

func (s *session) storagePlan(path string) object {
	s.t.Helper()
	return s.want(200, "GET", path+"/storage", nil)
}

func (s *session) limitMB(path string) int {
	s.t.Helper()
	return num(s.want(200, "GET", path, nil)["storage"].(object)["limit_mb"])
}

// recheck makes the nodes follow the limits now.
func (e *env) recheck() {
	e.t.Helper()
	if err := e.app.Deployments.CheckFiles(e.t.Context()); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) endStorage() {
	e.t.Helper()
	if err := e.app.Billing.EndStorage(e.t.Context()); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) usedMB(mb int) {
	e.exec.mu.Lock()
	defer e.exec.mu.Unlock()
	e.exec.filesMB = mb
}

func addon(gb, monthly int, active bool) object {
	return object{"kind": "storage", "amount": gb, "price_monthly_idr": monthly, "price_yearly_idr": monthly * 10, "is_active": active}
}

func TestExtraStorage(t *testing.T) {
	e, box := newMailEnv(t)
	admin, budi, sari := e.admin(), e.client("budi@example.com"), e.client("sari@example.com")
	ids, order := budi.place(object{"package_id": 4, "database_package_id": 7, "app": backend("api-budi")})
	id, path := ids[0], fmt.Sprintf("/deployments/%d", ids[0])
	if p := budi.storagePlan(path); p["blocked"] != "invalid_state" {
		t.Fatalf("an unpaid order cannot grow: %v", p)
	}
	budi.pay(order)
	admin.awaitStatus(id, "active")
	provisions := e.exec.count("provision@203.0.113.20")

	// The superadmin sells sizes. Those that are not sold do not show.
	admin.want(201, "POST", "/admin/addons", addon(50, 80_000, false))
	small := num(budi.storagePlan(path)["options"].([]any)[0].(object)["addon_id"])
	big := num(admin.want(201, "POST", "/admin/addons", addon(25, 45_000, true))["id"])
	if got := admin.want(422, "POST", "/admin/addons", addon(0, 45_000, true)); got["code"] != "validation_failed" {
		t.Fatalf("unexpected error %v", got)
	}
	admin.want(404, "PUT", "/admin/addons/99", addon(25, 45_000, true))

	e.endIn(budi, id, order, 15*dayM)
	p := budi.storagePlan(path)
	term := time.UnixMilli(expiry(budi, id))
	total := int(term.Sub(term.AddDate(0, -1, 0)).Hours()+12) / 24
	options := p["options"].([]any)
	if p["blocked"] != "" || num(p["included_gb"]) != 1 || num(p["days_left"]) != 15 || len(options) != 2 ||
		num(options[1].(object)["price_idr"]) != 45_000 || num(options[1].(object)["amount_idr"]) != 45_000*15/total {
		t.Fatalf("unexpected plan %v", p)
	}
	sari.want(404, "GET", path+"/storage", nil)
	sari.want(404, "POST", path+"/storage", object{"addon_id": small})
	if got := budi.want(409, "POST", path+"/storage", object{"addon_id": 99}); got["code"] != "addon_unavailable" {
		t.Fatalf("unexpected error %v", got)
	}

	buy := func(addon int) object {
		t.Helper()
		return budi.want(200, "POST", path+"/storage", object{"addon_id": addon})
	}
	first := buy(big)
	if again := buy(big); num(again["id"]) != num(first["id"]) {
		t.Fatal("an open purchase must be reused")
	}
	// A package upgrade is a separate invoice, and both stay open.
	upgrade := budi.upgrade(path, 5)
	inv := buy(small)
	for bill, status := range map[int]string{num(first["id"]): "cancelled", num(upgrade["id"]): "unpaid"} {
		if got := budi.want(200, "GET", fmt.Sprintf("/invoices/%d", bill), nil); got["status"] != status {
			t.Fatalf("got %v, want %s", got, status)
		}
	}
	if inv["description"] != "Penyimpanan tambahan 10 GB" || inv["description_en"] != "10 GB extra storage" || num(inv["upgrade_of"]) != order {
		t.Fatalf("unexpected invoice %v", inv)
	}
	before := expiry(budi, id)
	budi.pay(num(inv["id"]))
	e.recheck()
	if budi.limitMB(path) != 11*1024 || e.exec.count(fmt.Sprintf("limit-files:%d:%d@203.0.113.20", id, 11*1024)) != 1 ||
		e.exec.count("provision@203.0.113.20") != provisions || expiry(budi, id) != before {
		t.Fatalf("the storage must grow without a deployment: %v", e.exec.calls)
	}
	e.recheck()
	if e.exec.count(fmt.Sprintf("limit-files:%d:%d@203.0.113.20", id, 11*1024)) != 1 {
		t.Fatal("the node has this limit already")
	}

	// More of it adds up, and every term costs all of it.
	budi.pay(num(buy(big)["id"]))
	p = budi.storagePlan(path)
	want := 79_000 + 49_000 + 20_000 + 45_000
	if budi.limitMB(path) != 36*1024 || num(p["extra_gb"]) != 35 || num(p["extra_price_idr"]) != 65_000 || num(p["renewal_idr"]) != want {
		t.Fatalf("unexpected plan %v", p)
	}
	if r := budi.renewal(id); num(r["amount_idr"]) != want || !strings.Contains(r["description"].(string), "Penyimpanan tambahan 35 GB") {
		t.Fatalf("unexpected renewal %v", r)
	}
	// Later price changes do not touch what was sold.
	admin.want(200, "PUT", fmt.Sprintf("/admin/addons/%d", big), addon(25, 90_000, false))
	if p := budi.storagePlan(path); num(p["extra_price_idr"]) != 65_000 || len(p["options"].([]any)) != 1 {
		t.Fatalf("unexpected plan %v", p)
	}
	mails := e.mails(box, "Pembayaran")
	if len(mails) != 3 || strings.Contains(mails[2].Lines[0], "upgrade") || !strings.Contains(mails[2].Lines[0], "Tambahannya") {
		t.Fatalf("unexpected mails %+v", mails)
	}

	// Stopping it takes the price off the renewal, also when that is open.
	e.endIn(budi, id, order, 6*dayM)
	e.renew()
	open := num(budi.renewal(id)["invoice_id"])
	due := budi.want(200, "GET", fmt.Sprintf("/invoices/%d", open), nil)
	keep := func(yes bool) object {
		t.Helper()
		return budi.want(200, "PUT", path+"/storage/renewal", object{"renew": yes})
	}
	if p := keep(false); p["extra_ends"] != true || p["blocked"] != "storage_ending" || num(p["renewal_idr"]) != 128_000 {
		t.Fatalf("unexpected plan %v", p)
	}
	replaced := budi.want(200, "GET", fmt.Sprintf("/invoices/%d", num(budi.renewal(id)["invoice_id"])), nil)
	// The first purchase cost less than the least payment. The rest is taken off.
	credit := num(due["discount_idr"])
	if credit <= 0 || num(replaced["amount_idr"]) != 128_000-credit || replaced["due_at"] != due["due_at"] || num(replaced["id"]) == open {
		t.Fatalf("unexpected renewal %v, was %v", replaced, due)
	}
	if p := keep(true); p["extra_ends"] != false || num(p["renewal_idr"]) != want {
		t.Fatalf("unexpected plan %v", p)
	}
	keep(false)
	last := num(budi.renewal(id)["invoice_id"])
	if budi.limitMB(path) != 36*1024 {
		t.Fatal("paid storage stays until the end of the term")
	}
	e.usedMB(3000)
	budi.pay(last)
	// Paid early, so the term that included it still runs for some days.
	e.endStorage()
	if p := budi.storagePlan(path); budi.limitMB(path) != 36*1024 || p["extra_ends_at"] == nil || p["blocked"] != "storage_ending" || num(p["renewal_idr"]) != 128_000 {
		t.Fatalf("the extra storage is paid for until the old end: %v", p)
	}
	budi.want(409, "PUT", path+"/storage/renewal", object{"renew": true})
	e.backdate(`UPDATE deployments SET extra_storage_ends_at = 1 WHERE id = ?`, id)
	e.endStorage()
	if budi.limitMB(path) != 1024 || num(budi.storagePlan(path)["extra_gb"]) != 0 {
		t.Fatalf("the extra storage must be gone: %v", budi.storagePlan(path))
	}
	// While there is more than the limit, every check takes back what was freed.
	call := fmt.Sprintf("limit-files:%d:1024@203.0.113.20", id)
	e.recheck()
	before = int64(e.exec.count(call))
	e.usedMB(500)
	e.recheck()
	e.recheck()
	if after := int64(e.exec.count(call)); before < 1 || after != before+1 {
		t.Fatalf("got %d calls, then %d", before, after)
	}
	budi.want(409, "PUT", path+"/storage/renewal", object{"renew": false})
}

// A client who pays the old renewal first keeps what that renewal paid for.
func TestStorageStopsAfterThePaidTerm(t *testing.T) {
	e := newEnv(t)
	admin, budi := e.admin(), e.client("budi@example.com")
	id, order := budi.order("tokobudi")
	path := fmt.Sprintf("/deployments/%d", id)
	budi.pay(order)
	admin.awaitStatus(id, "active")
	budi.pay(num(budi.want(200, "POST", path+"/storage", object{"addon_id": 1})["id"]))
	if budi.limitMB(path) != 11*1024 || e.exec.count("provision@203.0.113.10") != 1 {
		t.Fatal("photos get their room at once")
	}
	budi.pay(num(budi.want(200, "POST", path+"/renewal", nil)["id"]))
	budi.want(200, "PUT", path+"/storage/renewal", object{"renew": false})
	if budi.limitMB(path) != 11*1024 {
		t.Fatal("the next term is paid for")
	}
	bill := budi.want(200, "POST", path+"/renewal", nil)
	if num(bill["amount_idr"]) != 49_000 {
		t.Fatalf("unexpected renewal %v", bill)
	}
	budi.pay(num(bill["id"]))
	e.backdate(`UPDATE deployments SET extra_storage_ends_at = 1 WHERE extra_storage_ends_at IS NOT NULL`)
	e.endStorage()
	if budi.limitMB(path) != 1024 {
		t.Fatal("the storage must end")
	}
}

func TestPackageStorageIsSetByTheSuperadmin(t *testing.T) {
	e := newEnv(t)
	admin, budi := e.admin(), e.client("budi@example.com")
	order := func(name string) (int, string) {
		ids, inv := budi.place(object{"package_id": 5, "app": backend(name)})
		budi.pay(inv)
		admin.awaitStatus(ids[0], "active")
		return ids[0], fmt.Sprintf("/deployments/%d", ids[0])
	}
	set := func(gb int) {
		t.Helper()
		admin.want(200, "PUT", "/admin/packages/5", object{"product": "backend", "slug": "backend-sedang", "name": "Backend Sedang", "price_monthly_idr": 149_000,
			"price_yearly_idr": 1_490_000, "is_active": true, "target_node_tag": "high-cpu", "features": object{"storage_gb": gb, "ram_mb": 1024, "cpu": 1, "items": []string{}}})
	}
	id, old := order("api-satu")
	set(8) // also starts a check, which may set the same limit once more
	e.recheck()
	if budi.limitMB(old) != 8*1024 || e.exec.count(fmt.Sprintf("limit-files:%d:%d@203.0.113.20", id, 8*1024)) == 0 {
		t.Fatalf("more storage is for everybody: %v", e.exec.calls)
	}
	set(3)
	set(2)
	_, recent := order("api-dua")
	if budi.limitMB(old) != 8*1024 || budi.limitMB(recent) != 2*1024 || e.exec.lastSite().Files.LimitMB != 2*1024 {
		t.Fatalf("less storage is for new orders only: %d and %d", budi.limitMB(old), budi.limitMB(recent))
	}
	set(10)
	if budi.limitMB(old) != 10*1024 || budi.limitMB(recent) != 10*1024 {
		t.Fatalf("got %d and %d", budi.limitMB(old), budi.limitMB(recent))
	}
}

func picture(t *testing.T, side int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, side, side))
	for i := range img.Pix {
		img.Pix[i] = 255
	}
	img.Set(1, 1, color.Black)
	var out bytes.Buffer
	if err := png.Encode(&out, img); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func TestPhotos(t *testing.T) {
	e := newEnv(t)
	admin, budi, sari := e.admin(), e.client("budi@example.com"), e.client("sari@example.com")
	id, order := budi.order("tokobudi")
	path := fmt.Sprintf("/deployments/%d", id)
	send := func(s *session, to string, body []byte) (int, object) {
		t.Helper()
		status, _, raw := s.sendRaw("POST", to+"/photos", "image/png", body)
		out := object{}
		json.Unmarshal(raw, &out) //nolint:errcheck // the checks below fail then
		return status, out
	}
	add := func() string {
		t.Helper()
		status, got := send(budi, path, picture(t, 40))
		if status != 201 {
			t.Fatalf("got %d: %v", status, got)
		}
		return got["data"].(object)["value"].(string)
	}
	save := func(status int, photo string) object {
		t.Helper()
		content := budi.want(200, "GET", path+"/content", nil)["content"].(object)
		content["photo_url"] = photo
		return budi.want(status, "PUT", path+"/content", object{"content": content})
	}

	// It can be filled in before the payment.
	photo := add()
	if !strings.HasPrefix(photo, "/photos/") || !strings.HasSuffix(photo, ".jpg") {
		t.Fatalf("got %q", photo)
	}
	save(200, photo)
	budi.pay(order)
	admin.awaitStatus(id, "active")
	if site := e.exec.lastSite(); len(site.Photos) != 1 || "/photos/"+site.Photos[0].Name != photo || !strings.Contains(site.Page, photo) {
		t.Fatalf("unexpected site %+v", site)
	}
	status, header, body := e.anonymous().sendRaw("GET", photo, "", nil)
	if status != 200 || header.Get("Content-Type") != "image/jpeg" || header.Get("X-Content-Type-Options") != "nosniff" || len(body) == 0 {
		t.Fatalf("got %d %v", status, header)
	}
	if status, _, _ := e.anonymous().sendRaw("GET", "/photos/..%2F..%2Fgo.mod", "", nil); status != 404 {
		t.Fatalf("got %d", status)
	}

	if status, _ := send(sari, path, picture(t, 40)); status != 404 {
		t.Fatalf("got %d", status)
	}
	if status, got := send(budi, path, []byte("<svg onload=alert(1)>")); status != 422 || got["error"].(object)["code"] != "invalid_photo" {
		t.Fatalf("got %d %v", status, got)
	}
	other, _ := sari.order("tokosari")
	_, foreign := send(sari, fmt.Sprintf("/deployments/%d", other), picture(t, 30))
	if got := save(409, foreign["data"].(object)["value"].(string)); got["code"] != "photo_missing" {
		t.Fatalf("a photo of another client: %v", got)
	}
	save(422, "/photos/../x.jpg")

	// Photos that the page does not show go away, but never the ones it shows.
	second := add()
	e.backdate(`UPDATE site_photos SET created_at = created_at - 90000000`)
	third := add()
	if err := e.app.Photos.Sweep(t.Context()); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]int{photo: 200, second: 404, third: 200} {
		if status, _, _ := e.anonymous().sendRaw("GET", name, "", nil); status != want {
			t.Fatalf("%s: got %d, want %d", name, status, want)
		}
	}
	save(200, third)
	if status, _, _ := e.anonymous().sendRaw("GET", photo, "", nil); status != 404 {
		t.Fatal("the replaced photo must be gone")
	}
	budi.want(200, "GET", path, nil)

	// The limit of the package.
	e.backdate(`UPDATE site_photos SET size_bytes = 1073741800 WHERE deployment_id = ?`, id)
	if status, got := send(budi, path, picture(t, 40)); status != 409 || got["error"].(object)["code"] != "storage_full" {
		t.Fatalf("got %d %v", status, got)
	}
	if got := budi.want(200, "GET", path, nil)["storage"].(object); num(got["used_mb"]) != 1024 || num(got["limit_mb"]) != 1024 {
		t.Fatalf("unexpected storage %v", got)
	}
	files, _ := os.ReadDir(e.app.Photos.Dir)
	if len(files) != 1 { // third; nobody saved the one of sari
		t.Fatalf("%d files are left", len(files))
	}
	api := e.client("dewi@example.com")
	ids, _ := api.place(object{"package_id": 4, "app": backend("api-dewi")})
	if status, _ := send(api, fmt.Sprintf("/deployments/%d", ids[0]), picture(t, 40)); status != 409 {
		t.Fatalf("got %d", status)
	}
}

// Packages and templates from before get their storage and photo fields.
func TestStorageMigration(t *testing.T) {
	e := newEnv(t)
	run := func(name string) {
		t.Helper()
		script, err := migrations.FS.ReadFile("000029_storage_addons." + name + ".sql")
		if err != nil {
			t.Fatal(err)
		}
		for part := range strings.SplitSeq(string(script), ";\n") {
			if strings.TrimSpace(part) == "" {
				continue
			}
			if _, err := e.raw(part); err != nil {
				t.Fatalf("%s: %v: %s", name, err, part)
			}
		}
	}
	run("down")
	e.backdate(`UPDATE packages SET features = JSON_REMOVE(features, '$.storage_gb') WHERE id = 1`)
	e.backdate(`UPDATE packages SET features = JSON_SET(JSON_ARRAY_APPEND(features, '$.items', 'Penyimpanan berkas 5 GB'), '$.items_en[4]', '5 GB file storage') WHERE id = 5`)
	run("up")
	page, err := e.store.PackageByID(t.Context(), 1)
	if err != nil || page.Features.StorageGB != 1 {
		t.Fatalf("got %+v: %v", page, err)
	}
	app, err := e.store.PackageByID(t.Context(), 5)
	if err != nil || len(app.Features.Items) != 4 || len(app.Features.ItemsEN) != 4 || strings.Contains(fmt.Sprint(app.Features), "berkas") {
		t.Fatalf("got %+v: %v", app, err)
	}
	list, err := e.store.SiteTemplates(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	photos := 0
	for _, s := range list {
		photos += strings.Count(fmt.Sprintf("%+v", s.Fields), "Type:image")
	}
	if photos == 0 {
		t.Fatal("no template takes photos")
	}
}
