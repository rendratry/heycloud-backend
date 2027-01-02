package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/rendratry/heycloud-backend/internal/domain"
	"github.com/rendratry/heycloud-backend/internal/orchestrator"
	"github.com/rendratry/heycloud-backend/internal/repository"
)

func (f *fakeExecutor) PrepareMove(ctx context.Context, m orchestrator.Move, _ orchestrator.LogFunc) (orchestrator.MovePlan, error) {
	if err := f.record("prepare", m.To); err != nil {
		return orchestrator.MovePlan{}, err
	}
	f.mu.Lock()
	f.site = m.Site
	f.move = m
	copying, pause := f.copying, f.pause
	f.mu.Unlock()
	if copying != nil {
		select {
		case <-copying:
		case <-ctx.Done():
			return orchestrator.MovePlan{}, ctx.Err()
		}
	}
	return orchestrator.MovePlan{Port: "3000", Status: "200", Pause: pause, SizeMB: 300}, nil
}

func (f *fakeExecutor) SwitchMove(_ context.Context, m orchestrator.Move, _ orchestrator.MovePlan, commit func() error, _ orchestrator.LogFunc) error {
	if m.Database != nil || m.Files != nil {
		m.Paused(true)
	}
	if err := f.record("switch", m.From); err != nil {
		return err
	}
	if m.Database != nil {
		f.setData(m.To.IP, f.getData(m.From.IP))
	}
	if m.Files != nil {
		f.setFiles(m.To.IP, f.getFiles(m.From.IP))
	}
	return commit()
}

func (f *fakeExecutor) OpenMove(_ context.Context, m orchestrator.Move, _ orchestrator.LogFunc) error {
	if err := f.record("open", m.To); err != nil {
		return err
	}
	if m.Paused != nil && (m.Database != nil || m.Files != nil) {
		m.Paused(false)
	}
	return nil
}

func (f *fakeExecutor) RevertMove(_ context.Context, m orchestrator.Move, _ orchestrator.LogFunc) error {
	return f.record("revert", m.From)
}

func (f *fakeExecutor) Relay(_ context.Context, m orchestrator.Move, _ orchestrator.LogFunc) error {
	f.mu.Lock()
	f.move = m
	f.mu.Unlock()
	return f.record("relay", m.From)
}

func (f *fakeExecutor) lastMove() orchestrator.Move {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.move
}

func (s *session) startMove(id, node int) object {
	s.t.Helper()
	return s.want(200, "PUT", fmt.Sprintf("/admin/deployments/%d/node", id), object{"node_id": node})
}

// awaitMove waits for a status of the latest move.
func (s *session) awaitMove(id int, status string) object {
	s.t.Helper()
	var m object
	for range 200 {
		m, _ = s.want(200, "GET", fmt.Sprintf("/admin/deployments/%d", id), nil)["move"].(object)
		if m["status"] == status {
			return m
		}
		time.Sleep(25 * time.Millisecond)
	}
	s.t.Fatalf("the move stayed %v, want %s", m, status)
	return nil
}

// moved brings a running service to another node.
func (s *session) moved(id, node int) object {
	s.t.Helper()
	s.startMove(id, node)
	m := s.awaitMove(id, domain.MoveRelaying)
	if d := s.want(200, "GET", fmt.Sprintf("/admin/deployments/%d", id), nil); num(d["vps_node_id"]) != node {
		s.t.Fatalf("unexpected deployment %v", d)
	}
	return m
}

// finished ends the forwarding.
func (s *session) finished(id int) {
	s.t.Helper()
	s.want(202, "POST", fmt.Sprintf("/admin/deployments/%d/move/finish", id), nil)
	s.awaitMove(id, domain.MoveDone)
}

// staff is the service in the console.
func (b *backupEnv) staff() string { return fmt.Sprintf("/admin/deployments/%d", b.id) }

// runMoves does not wait for the next round.
func (b *backupEnv) runMoves() {
	b.t.Helper()
	if err := b.app.Deployments.RunMoves(b.t.Context()); err != nil {
		b.t.Fatal(err)
	}
}

func TestLiveMove(t *testing.T) {
	b := newBackupEnv(t)
	b.exec.setData(appNode, "orders")
	b.exec.setFiles(appNode, "photos")
	provisions := b.exec.count("provision@" + otherNode)
	m := b.admin.moved(b.id, 1)
	if num(m["size_mb"]) != 300 || m["pause_ms"] == nil || m["keep_until"] == nil || m["from_node_ip"] != appNode || m["to_node_ip"] != otherNode {
		t.Fatalf("unexpected move %v", m)
	}
	if b.exec.getData(otherNode) != "orders" || b.exec.getFiles(otherNode) != "photos" {
		t.Fatal("the data did not move")
	}
	if b.exec.count("provision@"+otherNode) != provisions || b.exec.count("teardown@"+appNode) != 0 || b.admin.slots(1) != 1 || b.admin.slots(2) != 1 {
		t.Fatal("the old copy must stay, and nothing is installed again")
	}
	d := b.client.want(200, "GET", b.path, nil)
	if d["status"] != "active" || d["move"] != nil {
		t.Fatalf("unexpected deployment %v", d)
	}
	_, _, logs := b.client.do("GET", b.path+"/logs", nil)
	if !strings.Contains(logs, "sudah pindah ke server lain") || strings.Contains(logs, otherNode) || strings.Contains(logs, appNode) {
		t.Fatalf("unexpected client log %s", logs)
	}
	// Everything that happens later goes to the new node.
	b.exec.setData(otherNode, "more orders")
	b.client.want(202, "POST", b.path+"/redeploy", nil)
	b.admin.awaitStatus(b.id, "active")
	if b.exec.count("provision@"+otherNode) != provisions+1 || b.exec.lastSite().MoveDatabaseFrom != nil || b.exec.getData(otherNode) != "more orders" {
		t.Fatal("the service must be installed again on the new node, with its data")
	}
	if got := b.admin.want(409, "PUT", b.staff()+"/node", object{"node_id": 2}); got["code"] != "migration_pending" {
		t.Fatalf("got %v", got)
	}
	// A node that still forwards cannot be deleted.
	if got := b.admin.want(409, "DELETE", "/admin/nodes/2", nil); got["code"] == "" {
		t.Fatalf("got %v", got)
	}

	// The old copy stays for a day.
	if err := b.app.Deployments.CheckRelays(t.Context()); err != nil {
		t.Fatal(err)
	}
	b.admin.awaitMove(b.id, domain.MoveRelaying)
	b.backdate("UPDATE deployment_moves SET keep_until = 1")
	if err := b.app.Deployments.CheckRelays(t.Context()); err != nil {
		t.Fatal(err)
	}
	b.admin.awaitMove(b.id, domain.MoveDone)
	if b.exec.count("teardown@"+appNode) != 1 || b.admin.slots(1) != 1 || b.admin.slots(2) != 0 {
		t.Fatal("the old copy must be removed")
	}
	// And back again.
	b.admin.moved(b.id, 2)
	b.admin.finished(b.id)
	if b.exec.getData(appNode) != "more orders" || b.admin.slots(1) != 0 || b.admin.slots(2) != 1 {
		t.Fatal("the service did not move back")
	}
}

func TestFailedMoveGoesBack(t *testing.T) {
	b := newBackupEnv(t)
	b.exec.setData(appNode, "orders")
	onOld := func() {
		t.Helper()
		d := b.admin.want(200, "GET", b.staff(), nil)
		if d["status"] != "active" || num(d["vps_node_id"]) != 2 || b.admin.slots(1) != 0 || b.admin.slots(2) != 1 {
			t.Fatalf("the service must stay where it was: %v", d)
		}
	}

	// Nothing changes for visitors when the copy fails.
	b.exec.setFailOnly("prepare@"+otherNode, &orchestrator.MoveError{Code: orchestrator.MoveNoSpace, Err: errors.New("the disk is full")})
	b.admin.startMove(b.id, 1)
	if m := b.admin.awaitMove(b.id, domain.MoveFailed); m["error_code"] != "no_space" || m["error"] != "the disk is full" {
		t.Fatalf("unexpected move %v", m)
	}
	onOld()
	if b.exec.count("revert@"+appNode) != 0 || b.exec.count("teardown@"+otherNode) != 1 {
		t.Fatal("only the copy must be removed")
	}

	b.exec.setFailOnly("switch@"+appNode, &orchestrator.MoveError{Code: orchestrator.MoveDataDiffers, Err: errors.New("not the same")})
	b.admin.startMove(b.id, 1)
	if m := b.admin.awaitMove(b.id, domain.MoveFailed); m["error_code"] != "data_differs" || m["switched_at"] != nil {
		t.Fatalf("unexpected move %v", m)
	}
	onOld()
	if b.exec.count("revert@"+appNode) != 1 || b.exec.count("open@"+otherNode) != 0 {
		t.Fatal("the old node must serve again")
	}

	// A long pause needs permission.
	b.exec.setFail(nil)
	b.exec.setPause(10 * time.Minute)
	b.admin.startMove(b.id, 1)
	if m := b.admin.awaitMove(b.id, domain.MoveFailed); m["error_code"] != "long_pause" || num(m["estimate_ms"]) != 600_000 {
		t.Fatalf("unexpected move %v", m)
	}
	onOld()
	b.admin.want(200, "PUT", b.staff()+"/node", object{"node_id": 1, "allow_long_pause": true})
	b.admin.awaitMove(b.id, domain.MoveRelaying)
	if _, _, logs := b.client.do("GET", b.path+"/logs", nil); strings.Contains(logs, "disk is full") || strings.Contains(logs, "not the same") {
		t.Fatalf("clients must not see why a move failed: %s", logs)
	}
}

func (f *fakeExecutor) setPause(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pause = d
}

func (f *fakeExecutor) setCopying(c chan struct{}) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.copying = c
}

func TestMoveWhileItCopies(t *testing.T) {
	b := newBackupEnv(t)
	copying := make(chan struct{})
	b.exec.setCopying(copying)
	b.admin.startMove(b.id, 1)
	b.admin.awaitMove(b.id, domain.MoveCopying)

	// Work on the same service waits or is refused.
	for _, action := range []string{"restart", "suspend"} {
		if got := b.admin.want(409, "POST", b.staff()+"/"+action, nil); got["code"] != "move_running" {
			t.Fatalf("%s: got %v", action, got)
		}
	}
	if got := b.admin.want(409, "POST", b.staff()+"/move/finish", nil); got["code"] != "move_running" {
		t.Fatalf("got %v", got)
	}
	provisions := b.exec.count("provision@" + appNode)
	b.client.want(202, "POST", b.path+"/redeploy", nil)
	time.Sleep(200 * time.Millisecond)
	if b.exec.count("provision@"+appNode) != provisions {
		t.Fatal("a new version must wait for the move")
	}

	// Cancelling leaves the service where it is, and then the work goes on.
	b.admin.want(202, "POST", b.staff()+"/move/cancel", nil)
	b.admin.awaitMove(b.id, domain.MoveCancelled)
	b.admin.awaitStatus(b.id, "active")
	if b.exec.count("provision@"+appNode) != provisions+1 || b.exec.count("teardown@"+otherNode) != 1 || b.admin.slots(1) != 0 {
		t.Fatal("the service must stay and be installed again")
	}
	b.admin.want(404, "POST", b.staff()+"/move/cancel", nil)

	// Clients and staff without the feature cannot move anything.
	b.client.want(403, "POST", b.staff()+"/move/cancel", nil)
	close(copying)
}

// After a restart of the API nobody knows how far the nodes are.
func TestMoveAfterARestart(t *testing.T) {
	b := newBackupEnv(t)
	ctx := t.Context()
	recover := func(status string) {
		t.Helper()
		one, two, admin := int64(1), int64(2), int64(1)
		if ok, err := b.store.ReserveSlot(ctx, 1); err != nil || !ok {
			t.Fatal(ok, err)
		}
		if err := b.store.CreateMove(ctx, &domain.Move{DeploymentID: int64(b.id), FromNodeID: &two, ToNodeID: &one, RequestedBy: &admin}); err != nil {
			t.Fatal(err)
		}
		b.backdate("UPDATE deployment_moves SET status = ? WHERE finished_at IS NULL", status)
		if err := b.store.RecoverMoves(ctx); err != nil {
			t.Fatal(err)
		}
	}
	// During the switch nobody used the new node yet.
	recover(domain.MoveSwitching)
	b.runMoves()
	b.admin.awaitMove(b.id, domain.MoveFailed)
	if b.exec.count("revert@"+appNode) != 1 || b.admin.slots(1) != 0 {
		t.Fatal("the old node must serve again")
	}
	// A copy starts again.
	recover(domain.MoveCopying)
	b.runMoves()
	b.admin.awaitMove(b.id, domain.MoveRelaying)
	if b.exec.count("prepare@"+otherNode) != 1 {
		t.Fatal("the copy must start again")
	}
}

// Once the new node has the service, there is no way back.
func TestMoveOpensInTheEnd(t *testing.T) {
	b := newBackupEnv(t)
	b.exec.setFailOnly("open@"+otherNode, errors.New("connection lost"))
	b.admin.startMove(b.id, 1)
	b.admin.awaitMove(b.id, domain.MoveOpening)
	for range 200 { // the status is there before the attempt
		if b.exec.count("open@"+otherNode) > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	b.exec.setFailOnly("relay@"+appNode, errors.New("the old node is down"))
	b.runMoves()
	if m := b.admin.awaitMove(b.id, domain.MoveRelaying); m["keep_until"] != nil {
		t.Fatalf("unexpected move %v", m)
	}
	if b.exec.count("revert@"+appNode) != 0 || b.exec.count("open@"+otherNode) < 2 {
		t.Fatal("only the new node may serve")
	}
	b.exec.setFail(nil)
	if err := b.app.Deployments.CheckRelays(t.Context()); err != nil {
		t.Fatal(err)
	}
	if m := b.admin.awaitMove(b.id, domain.MoveRelaying); m["keep_until"] == nil {
		t.Fatal("forwarding must be tried again")
	}
	// An old node that never comes back does not block anything.
	b.exec.setFailOnly("teardown@"+appNode, errors.New("the old node is gone"))
	b.admin.finished(b.id)
	if b.admin.slots(2) != 0 {
		t.Fatal("the slot must be free")
	}
}

func TestMoveOfASuspendedService(t *testing.T) {
	b := newBackupEnv(t)
	b.exec.setData(appNode, "orders")
	b.admin.want(202, "POST", b.staff()+"/suspend", nil)
	b.admin.awaitStatus(b.id, "suspended")
	b.admin.startMove(b.id, 1)
	b.admin.awaitMove(b.id, domain.MoveRelaying)
	if !b.exec.lastMove().Suspended || b.exec.getData(otherNode) != "orders" {
		t.Fatal("the service must move without being started")
	}
	b.admin.want(202, "POST", b.staff()+"/unsuspend", nil)
	b.admin.awaitStatus(b.id, "active")
	if b.exec.count("unsuspend@"+otherNode) != 1 {
		t.Fatal("it must start on the new node")
	}
}

// Everything asked for at the same moment as the switch.
func TestMoveIsSavedOnce(t *testing.T) {
	b := newBackupEnv(t)
	b.admin.moved(b.id, 1)
	m, err := b.store.OpenMove(t.Context(), int64(b.id))
	if err != nil {
		t.Fatal(err)
	}
	err = b.store.InTx(t.Context(), func(tx *repository.Store) error {
		ok, err := tx.CommitMove(t.Context(), m)
		if ok {
			return errors.New("saved twice")
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}
