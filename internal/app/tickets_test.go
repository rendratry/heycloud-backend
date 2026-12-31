package app

import (
	"fmt"
	"testing"
)

func ticket(extra object) object {
	o := object{"subject": "Website tidak bisa dibuka", "category": "technical", "message": "Muncul halaman kosong."}
	for k, v := range extra {
		o[k] = v
	}
	return o
}

func (s *session) ticketCount(path string) int {
	s.t.Helper()
	return num(s.want(200, "GET", path+"/summary", nil)["count"])
}

func TestTicketConversation(t *testing.T) {
	e := newEnv(t)
	admin, budi, sari := e.admin(), e.client("budi@example.com"), e.client("sari@example.com")
	ids, _ := budi.place(object{"package_id": 1, "site": site("tokobudi", 1)})

	created := budi.want(201, "POST", "/tickets", ticket(object{"deployment_id": ids[0], "message": "  Halo\nTolong dicek.  "}))
	path := fmt.Sprintf("/tickets/%d", num(created["id"]))
	if created["status"] != "open" || created["site_name"] == nil || created["waiting_since"] == nil {
		t.Fatalf("unexpected ticket %v", created)
	}
	if got := created["messages"].([]any)[0].(object); got["body"] != "Halo\nTolong dicek." || got["is_staff"] != false {
		t.Fatalf("unexpected message %v", got)
	}

	// Another client must not see, answer or close it, or attach the service.
	sari.want(404, "GET", path, nil)
	sari.want(404, "POST", path+"/messages", object{"message": "halo"})
	sari.want(404, "POST", path+"/close", nil)
	sari.want(404, "POST", "/tickets", ticket(object{"deployment_id": ids[0]}))
	sari.want(403, "GET", "/admin"+path, nil)
	sari.want(403, "GET", "/admin/tickets", nil)
	sari.want(403, "POST", "/admin"+path+"/messages", object{"message": "halo"})
	if _, list, _ := sari.do("GET", "/tickets", nil); len(list["data"].([]any)) != 0 {
		t.Fatalf("a client sees tickets of others: %v", list)
	}

	// A second message keeps the client's place in the queue.
	again := budi.want(201, "POST", path+"/messages", object{"message": "Masih sama."})
	if again["waiting_since"] != created["waiting_since"] {
		t.Fatalf("waiting_since moved: %v", again)
	}
	if n := admin.ticketCount("/admin/tickets"); n != 1 {
		t.Fatalf("got %d waiting tickets", n)
	}

	answered := admin.want(201, "POST", "/admin"+path+"/messages", object{"message": "Sudah kami perbaiki."})
	if answered["status"] != "answered" || answered["waiting_since"] != nil || answered["user_email"] != "budi@example.com" {
		t.Fatalf("unexpected ticket %v", answered)
	}
	if admin.ticketCount("/admin/tickets") != 0 || budi.ticketCount("/tickets") != 1 || sari.ticketCount("/tickets") != 0 {
		t.Fatal("unexpected counts after the answer")
	}
	// Staff looking at the ticket does not mark it as read.
	admin.want(200, "GET", "/admin"+path, nil)
	seen := budi.want(200, "GET", path, nil)
	last := seen["messages"].([]any)[2].(object)
	if seen["is_client_unread"] != true || last["is_staff"] != true || last["author_name"] != "" {
		t.Fatalf("unexpected ticket %v", seen)
	}
	if budi.ticketCount("/tickets") != 0 {
		t.Fatal("the ticket is still unread")
	}

	if got := budi.want(200, "POST", path+"/close", nil); got["status"] != "closed" {
		t.Fatalf("unexpected ticket %v", got)
	}
	if got := budi.want(201, "POST", path+"/messages", object{"message": "Muncul lagi."}); got["status"] != "open" {
		t.Fatalf("a message did not reopen the ticket: %v", got)
	}
	if got := admin.want(200, "POST", "/admin"+path+"/close", nil); got["status"] != "closed" || got["waiting_since"] != nil {
		t.Fatalf("unexpected ticket %v", got)
	}
}

func TestTicketQueueAndLimits(t *testing.T) {
	e := newEnv(t)
	admin, budi, sari := e.admin(), e.client("budi@example.com"), e.client("sari@example.com")
	first := budi.want(201, "POST", "/tickets", ticket(object{"subject": "Pertama"}))
	sari.want(201, "POST", "/tickets", ticket(object{"subject": "Kedua", "category": "billing"}))
	third := budi.want(201, "POST", "/tickets", ticket(object{"subject": "Ketiga"}))
	admin.want(201, "POST", fmt.Sprintf("/admin/tickets/%d/messages", num(first["id"])), object{"message": "Siap."})

	subjects := func(query string) (out []string) {
		_, list, _ := admin.do("GET", "/admin/tickets"+query, nil)
		for _, row := range list["data"].([]any) {
			out = append(out, row.(object)["subject"].(string))
		}
		return out
	}
	for query, want := range map[string]string{
		"":                      "[Kedua Ketiga Pertama]",
		"?status=answered":      "[Pertama]",
		"?q=sari@":              "[Kedua]",
		"?q=ketiga&status=open": "[Ketiga]",
		fmt.Sprintf("?q=%%23%d", num(third["id"])): "[Ketiga]",
	} {
		if got := fmt.Sprint(subjects(query)); got != want {
			t.Errorf("%q: got %s, want %s", query, got, want)
		}
	}

	budi.want(422, "POST", "/tickets", ticket(object{"message": "   "}))
	budi.want(422, "POST", "/tickets", ticket(object{"category": "gosip"}))
	for range 8 {
		budi.want(201, "POST", "/tickets", ticket(nil))
	}
	if got := budi.want(409, "POST", "/tickets", ticket(nil)); got["code"] != "too_many_open_tickets" {
		t.Fatalf("unexpected error %v", got)
	}
	budi.want(200, "POST", fmt.Sprintf("/tickets/%d/close", num(first["id"])), nil)
	budi.want(201, "POST", "/tickets", ticket(nil))
}
