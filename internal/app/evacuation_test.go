package app

import (
	"errors"
	"fmt"
	"testing"
	"time"
)

// left maps the services that still need a node to their state.
func (s *session) left(node int) map[int]string {
	s.t.Helper()
	out := map[int]string{}
	for _, v := range s.want(200, "GET", fmt.Sprintf("/admin/nodes/%d/evacuation", node), nil)["services"].([]any) {
		out[num(v.(object)["id"])] = v.(object)["state"].(string)
	}
	return out
}

func (s *session) awaitLeft(node int, want map[int]string) {
	s.t.Helper()
	got := map[int]string{}
	for range 200 {
		if got = s.left(node); fmt.Sprint(got) == fmt.Sprint(want) {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	s.t.Fatalf("node %d has %v, want %v", node, got, want)
}

func TestEmptyingANode(t *testing.T) {
	e := newEnv(t)
	admin, client := e.admin(), e.client("budi@example.com")
	const old = "/admin/nodes/1"
	page, suspended, broken := client.live("toko-satu"), client.live("toko-dua"), client.live("toko-tiga")
	unpaid, _ := client.order("toko-empat")
	admin.want(200, "PUT", fmt.Sprintf("/admin/deployments/%d/node", unpaid), object{"node_id": 1})
	admin.want(202, "POST", fmt.Sprintf("/admin/deployments/%d/suspend", suspended), nil)
	admin.awaitStatus(suspended, "suspended")
	e.exec.setFail(errors.New("docker is down"))
	admin.want(202, "POST", fmt.Sprintf("/admin/deployments/%d/provision", broken), nil)
	admin.awaitStatus(broken, "failed")
	e.exec.setFail(nil)
	admin.awaitLeft(1, map[int]string{page: "ready", suspended: "ready", broken: "broken", unpaid: "unpaid"})

	// Only node 2 is left, which lacks the tag of landing pages.
	out := admin.want(202, "POST", old+"/evacuation", object{})
	if num(out["started"]) != 0 || num(out["no_room"]) != 3 {
		t.Fatalf("unexpected result %v", out)
	}
	if n := admin.want(200, "GET", old, nil); n["status"] != "maintenance" {
		t.Fatalf("the node must take no new services: %v", n)
	}
	for _, target := range []int{1, 999} {
		if code, _, _ := admin.do("POST", old+"/evacuation", object{"to_node_id": target}); code != 409 && code != 404 {
			t.Fatalf("moving to node %d: got %d", target, code)
		}
	}

	// Staff may choose it all the same. One service fails and stays.
	e.exec.setFailOnly("switch@203.0.113.10", errors.New("connection lost"))
	if out = admin.want(202, "POST", old+"/evacuation", object{"to_node_id": 2}); num(out["started"]) != 3 || num(out["no_room"]) != 0 {
		t.Fatalf("unexpected result %v", out)
	}
	admin.awaitLeft(1, map[int]string{page: "ready", suspended: "ready", broken: "broken"})
	if m := admin.awaitMove(page, "failed"); m["error"] != "connection lost" {
		t.Fatalf("unexpected move %v", m)
	}
	e.exec.setFail(nil)
	admin.want(202, "POST", old+"/evacuation", object{"to_node_id": 2})
	admin.awaitLeft(1, map[int]string{page: "forwarding", suspended: "forwarding", broken: "broken"})
	for id, status := range map[int]string{page: "active", suspended: "suspended"} {
		if d := admin.awaitStatus(id, status); num(d["vps_node_id"]) != 2 {
			t.Fatalf("unexpected deployment %v", d)
		}
	}
	// They are not ready to leave the new node yet.
	admin.awaitLeft(2, map[int]string{page: "arriving", suspended: "arriving", unpaid: "unpaid"})

	// The broken one goes by hand.
	admin.want(200, "PUT", fmt.Sprintf("/admin/deployments/%d/node", broken), object{"node_id": 2})
	admin.want(202, "POST", fmt.Sprintf("/admin/deployments/%d/provision", broken), nil)
	admin.awaitStatus(broken, "active")
	admin.want(409, "DELETE", old, nil)
	admin.want(202, "POST", old+"/evacuation/finish", nil)
	admin.awaitLeft(1, map[int]string{})
	if admin.slots(1) != 0 || admin.slots(2) != 4 {
		t.Fatalf("%d and %d places are taken", admin.slots(1), admin.slots(2))
	}
	admin.want(204, "DELETE", old, nil)
}

func TestEmptyingIsCancelled(t *testing.T) {
	e := newEnv(t)
	admin, client := e.admin(), e.client("budi@example.com")
	one, two := client.live("toko-satu"), client.live("toko-dua")
	copying := make(chan struct{})
	defer close(copying)
	e.exec.setCopying(copying)
	admin.want(202, "POST", "/admin/nodes/1/evacuation", object{"to_node_id": 2})
	admin.awaitMove(one, "copying")
	admin.awaitLeft(1, map[int]string{one: "moving", two: "moving"})
	// A second click starts nothing twice.
	if out := admin.want(202, "POST", "/admin/nodes/1/evacuation", object{"to_node_id": 2}); num(out["started"]) != 0 || num(out["no_room"]) != 0 {
		t.Fatalf("unexpected result %v", out)
	}
	admin.want(202, "POST", "/admin/nodes/1/evacuation/cancel", nil)
	admin.awaitLeft(1, map[int]string{one: "ready", two: "ready"})
	if admin.slots(1) != 2 || admin.slots(2) != 0 {
		t.Fatal("the services must stay")
	}
}

func TestEmptyingSpreadsTheServices(t *testing.T) {
	e := newEnv(t)
	admin, client := e.admin(), e.client("budi@example.com")
	ids := []int{client.live("toko-satu"), client.live("toko-dua"), client.live("toko-tiga")}
	nodes := []int{}
	for _, ip := range []string{"203.0.113.40", "203.0.113.41"} {
		in := newNode(ip)
		in["name"], in["tags"], in["max_deployments"] = "baru-"+ip, []string{"umkm-shared"}, 1
		id := num(admin.want(201, "POST", "/admin/nodes", in)["id"])
		admin.awaitSetup(fmt.Sprintf("/admin/nodes/%d", id), "ready")
		nodes = append(nodes, id)
	}
	// Two places for three services.
	if out := admin.want(202, "POST", "/admin/nodes/1/evacuation", object{}); num(out["started"]) != 2 || num(out["no_room"]) != 1 {
		t.Fatalf("unexpected result %v", out)
	}
	admin.awaitLeft(1, map[int]string{ids[0]: "forwarding", ids[1]: "forwarding", ids[2]: "ready"})
	for _, id := range nodes {
		if admin.slots(id) != 1 {
			t.Fatalf("node %d has %d services", id, admin.slots(id))
		}
	}
}
