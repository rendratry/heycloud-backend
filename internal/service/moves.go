package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/rendratry/heycloud-backend/internal/domain"
	"github.com/rendratry/heycloud-backend/internal/orchestrator"
	"github.com/rendratry/heycloud-backend/internal/repository"
)

// Live moves between nodes, see orchestrator/move.go for what happens on the
// servers. The status of the deployment does not change, so clients notice at
// most that one page loads slowly. Moves run one after another: each of them
// sends everything through this process.

const (
	// copyTimeout covers the copy while the service runs.
	copyTimeout = 6 * time.Hour
	// maxPause is the longest rehearsal that is followed by a switch, unless
	// staff allowed more. Visitors wait for up to five minutes, see site.caddy.tmpl.
	maxPause         = 2 * time.Minute
	switchTimeout    = 4*time.Minute + 30*time.Second
	longPauseTimeout = 2 * time.Hour
	// settleTimeout covers opening and reverting, which also go on during a shutdown.
	settleTimeout = 4 * time.Minute
	// keepOldCopy is how long the old node forwards visitors and keeps its copy.
	keepOldCopy  = 24 * time.Hour
	relayRecheck = 10 * time.Minute

	// moveRetry is short, because visitors may be waiting.
	moveRetry = 5 * time.Second

	moveLongPause = "long_pause"
	moveChanged   = "service_changed"
	moveOther     = "failed"
)

var (
	errMoving = domain.E(domain.KindConflict, "move_running", "the service is moving to another node; wait until that is done, or cancel the move")
	// errMoveOpen also covers the time in which the old node forwards visitors.
	errMoveOpen      = domain.E(domain.KindConflict, "migration_pending", "finish the current move first")
	errMoveCancelled = errors.New("cancelled by staff")
)

// planMove checks a locked deployment and queues its move. It reports false
// when the service is on that node already.
func planMove(ctx context.Context, tx *repository.Store, d domain.Deployment, nodeID, by int64, allowLongPause bool) (bool, error) {
	if _, err := tx.NodeByID(ctx, nodeID); err != nil {
		return false, orNotFound(err, "node")
	}
	if d.NodeID != nil && *d.NodeID == nodeID {
		return false, nil
	}
	if open, err := tx.HasOpenMove(ctx, d.ID); err != nil {
		return false, err
	} else if open || d.NodeID == nil || d.PreviousNodeID != nil {
		return false, errMoveOpen
	}
	ok, err := tx.ReserveSlot(ctx, nodeID)
	if err != nil {
		return false, err
	}
	if !ok {
		return false, domain.E(domain.KindConflict, "node_unavailable", "the node is not active, not set up yet or has no free capacity")
	}
	return true, tx.CreateMove(ctx, &domain.Move{DeploymentID: d.ID, FromNodeID: d.NodeID, ToNodeID: &nodeID, RequestedBy: &by, AllowLongPause: allowLongPause})
}

// waitsForMove reports whether a job has to come back after a move.
func (s *Deployments) waitsForMove(ctx context.Context, j job) bool {
	moving, err := s.Store.IsMoving(ctx, j.id)
	if err != nil && ctx.Err() == nil {
		slog.Error("cannot check for a move", "deployment_id", j.id, "error", err)
	}
	return err != nil || moving
}

// RunMoves works on every move that has something to do.
func (s *Deployments) RunMoves(ctx context.Context) error {
	ids, err := s.Store.MovesToRun(ctx)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if ctx.Err() != nil {
			return nil
		}
		if err := s.runMove(ctx, id); err != nil {
			slog.Error("cannot work on a move", "move_id", id, "error", err)
			time.AfterFunc(moveRetry, func() { recheck(s.movesDue) })
		}
	}
	return nil
}

func (s *Deployments) runMove(ctx context.Context, id int64) (err error) {
	m, err := s.Store.MoveByID(ctx, id)
	if err != nil {
		return err
	}
	value, _ := s.locks.LoadOrStore(m.DeploymentID, &sync.Mutex{})
	mu := value.(*sync.Mutex)
	if !mu.TryLock() {
		return nil // tried again within seconds
	}
	// Work that waited for the move goes on now.
	defer recheck(s.queuedDue)
	defer mu.Unlock()
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("panic: %v", p)
		}
	}()
	if m, err = s.Store.MoveByID(ctx, id); err != nil {
		return err
	}
	switch m.Status {
	case domain.MoveQueued:
		return s.startMove(ctx, m)
	case domain.MoveReverting:
		return s.revertMove(ctx, m)
	case domain.MoveOpening:
		return s.openMove(ctx, m, nil)
	case domain.MoveRelaying:
		if m.FinishRequested {
			return s.endRelay(ctx, m, true)
		}
	}
	return nil
}

func (s *Deployments) moveLog(ctx context.Context, m domain.Move, node *int64) orchestrator.LogFunc {
	log := s.logger(ctx, m.DeploymentID, node, domain.ActionMigrate)
	// What the nodes say is for staff. Clients only read what is written here.
	return func(level, message string, _ bool) { log(level, message, false) }
}

// logTrouble leaves out what the last try said already.
func (s *Deployments) logTrouble(m domain.Move, log orchestrator.LogFunc, message string) {
	if last, _ := s.moveTrouble.Swap(m.ID, message); last != message {
		log(domain.LevelError, message, false)
	}
}

// liveMove collects what the nodes need to know.
func (s *Deployments) liveMove(ctx context.Context, m domain.Move, d domain.Deployment) (out orchestrator.Move, err error) {
	if m.FromNodeID == nil || m.ToNodeID == nil {
		return out, errors.New("one of the nodes was deleted")
	}
	pkg, err := s.Store.PackageByID(ctx, d.PackageID)
	if err != nil {
		return out, err
	}
	if out.Site, err = s.site(ctx, d, pkg); err != nil {
		return out, err
	}
	if _, out.From, err = s.target(ctx, *m.FromNodeID); err != nil {
		return out, err
	}
	if _, out.To, err = s.target(ctx, *m.ToNodeID); err != nil {
		return out, err
	}
	db, err := s.Store.DatabaseOf(ctx, d.ID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return out, err
	}
	if err == nil && db.NodeID != nil {
		if _, err := s.attachDatabase(ctx, d, &out.Site); err != nil {
			return out, err
		}
		out.MoveDatabaseFrom = nil
	}
	if d.FilesNodeID != nil {
		out.Files = &orchestrator.Files{LimitMB: filesLimitMB(d, pkg.Features)}
	}
	out.Suspended = d.Status == domain.StatusSuspended
	return out, nil
}

// readyToMove reports whether the service is at rest. Work that was asked for
// before the move comes first.
func (s *Deployments) readyToMove(ctx context.Context, m domain.Move, d domain.Deployment) (ready bool, err error) {
	if d.NodeID == nil || m.FromNodeID == nil || *d.NodeID != *m.FromNodeID || d.PreviousNodeID != nil {
		return false, errors.New("the service is not on the node it should move from")
	}
	switch d.Status {
	case domain.StatusActive, domain.StatusSuspended:
	case domain.StatusQueued, domain.StatusProvisioning:
		return false, nil
	default:
		return false, fmt.Errorf("a %s service cannot move while it runs; repair it first", d.Status)
	}
	if d.IsUpdating() || d.FilesRestore != nil || d.ResizedFrom != nil && d.Status == domain.StatusActive {
		return false, nil
	}
	db, err := s.Store.DatabaseOf(ctx, d.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return true, nil
	}
	return err == nil && db.Restore == nil && !(db.Status == domain.DatabaseQueued && d.Status == domain.StatusActive), err
}

func (s *Deployments) startMove(parent context.Context, m domain.Move) error {
	if m.CancelRequested {
		return s.dropMove(parent, m, domain.MoveQueued, errMoveCancelled)
	}
	d, err := s.Store.DeploymentByID(parent, m.DeploymentID)
	if err != nil {
		return err
	}
	ready, err := s.readyToMove(parent, m, d)
	if err != nil {
		if parent.Err() != nil {
			return nil
		}
		return s.dropMove(parent, m, domain.MoveQueued, &orchestrator.MoveError{Code: moveChanged, Err: err})
	}
	if !ready {
		return nil
	}
	claimed, err := s.Store.SetMoveStatus(parent, m.ID, domain.MoveQueued, domain.MoveCopying)
	if err != nil || !claimed {
		return err
	}
	ctx, cancel := context.WithCancelCause(parent)
	defer cancel(nil)
	s.cancelMoves.Store(m.ID, cancel)
	defer s.cancelMoves.Delete(m.ID)
	// It may have been cancelled between the two.
	if now, err := s.Store.MoveByID(ctx, m.ID); err == nil && now.CancelRequested {
		cancel(errMoveCancelled)
	}

	log := s.moveLog(parent, m, m.ToNodeID)
	live, err := s.liveMove(ctx, m, d)
	var plan orchestrator.MovePlan
	if err == nil {
		log(domain.LevelInfo, fmt.Sprintf("moving from %s to %s, the service keeps running", live.From.IP, live.To.IP), false)
		timed, stop := context.WithTimeout(ctx, copyTimeout)
		plan, err = s.Executor.PrepareMove(timed, live, log)
		stop()
	}
	if err == nil {
		log(domain.LevelInfo, fmt.Sprintf("everything is copied, %d MB; the last changes will take about %s", plan.SizeMB, plan.Pause.Round(time.Second)), false)
		err = s.Store.SaveMovePlan(ctx, m.ID, plan.SizeMB, plan.Pause.Milliseconds())
	}
	if err == nil && plan.Pause > maxPause && !m.AllowLongPause && !live.Suspended {
		err = &orchestrator.MoveError{Code: moveLongPause, Err: fmt.Errorf("the service would be away for about %s", plan.Pause.Round(time.Second))}
	}
	if err == nil {
		// From here on the move cannot be cancelled.
		switching, switchErr := s.Store.SetMoveStatus(ctx, m.ID, domain.MoveCopying, domain.MoveSwitching)
		if err = switchErr; err == nil && !switching {
			err = errMoveCancelled
		}
	}
	if err != nil {
		if context.Cause(ctx) == errMoveCancelled {
			err = errMoveCancelled
		}
		return s.abandonCopy(parent, m, live, err)
	}
	return s.switchMove(parent, m, live, plan)
}

// abandonCopy gives up while the old node still serves.
func (s *Deployments) abandonCopy(parent context.Context, m domain.Move, live orchestrator.Move, cause error) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), settleTimeout)
	defer cancel()
	if live.Suspended && live.Database != nil {
		// Its database was started for the copy.
		if err := s.Executor.RevertMove(ctx, live, s.moveLog(ctx, m, m.FromNodeID)); err != nil {
			s.moveLog(ctx, m, m.FromNodeID)(domain.LevelWarn, "the database of the suspended service may still run: "+err.Error(), false)
		}
	}
	// A failed switch to "switching" may have been saved after all.
	from := domain.MoveCopying
	if now, err := s.Store.MoveByID(ctx, m.ID); err != nil {
		return err
	} else if now.Status == domain.MoveSwitching {
		from = now.Status
	}
	if parent.Err() != nil && cause != errMoveCancelled {
		_, err := s.Store.SetMoveStatus(ctx, m.ID, from, domain.MoveQueued)
		return err
	}
	s.clearNewNode(ctx, m, live)
	return s.dropMove(ctx, m, from, cause)
}

func (s *Deployments) clearNewNode(ctx context.Context, m domain.Move, live orchestrator.Move) {
	if live.To.IP == "" {
		return
	}
	log := s.moveLog(ctx, m, m.ToNodeID)
	if err := s.Executor.Teardown(ctx, live.To, live.Site, log); err != nil {
		log(domain.LevelWarn, fmt.Sprintf("the unfinished copy in /opt/heycloud/sites/%d was not removed: %v", m.DeploymentID, err), false)
	}
}

// dropMove ends a move that did not happen, and gives the slot back.
func (s *Deployments) dropMove(ctx context.Context, m domain.Move, from string, cause error) error {
	to, code, message := domain.MoveFailed, moveOther, cause.Error()
	var known *orchestrator.MoveError
	if errors.As(cause, &known) {
		code = known.Code
	}
	if cause == errMoveCancelled {
		to, code, message = domain.MoveCancelled, "", ""
	}
	err := s.Store.InTx(ctx, func(tx *repository.Store) error {
		ended, err := tx.EndMove(ctx, m.ID, from, to)
		if err != nil || !ended {
			return err
		}
		if code != "" {
			if err := tx.NoteMoveError(ctx, m.ID, code, shorten(message, 1000)); err != nil {
				return err
			}
		}
		if m.ToNodeID == nil {
			return nil
		}
		return tx.ReleaseSlot(ctx, *m.ToNodeID)
	})
	if err != nil {
		return err
	}
	log := s.moveLog(ctx, m, m.FromNodeID)
	if to == domain.MoveCancelled {
		log(domain.LevelInfo, "move cancelled, the service stays where it is", false)
	} else {
		log(domain.LevelError, "move failed, the service stays where it is: "+message, false)
	}
	return nil
}

func (s *Deployments) switchMove(parent context.Context, m domain.Move, live orchestrator.Move, plan orchestrator.MovePlan) error {
	limit := switchTimeout
	if m.AllowLongPause || live.Suspended {
		limit = longPauseTimeout
	}
	ctx, cancel := context.WithTimeout(parent, limit)
	defer cancel()
	log := s.moveLog(parent, m, m.ToNodeID)
	var waitingSince time.Time
	live.Paused = func(waiting bool) {
		if waiting {
			waitingSince = time.Now()
			log(domain.LevelInfo, "visitors wait while the last changes are copied", false)
			return
		}
		pause := time.Since(waitingSince)
		log(domain.LevelInfo, fmt.Sprintf("visitors are served again after %.1f seconds", pause.Seconds()), false)
		if err := s.Store.SaveMovePause(context.WithoutCancel(parent), m.ID, pause.Milliseconds()); err != nil {
			slog.Error("cannot save the pause of a move", "move_id", m.ID, "error", err)
		}
	}
	commit := func() error {
		// Once this runs it must end with a clear answer.
		saved, stop := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
		defer stop()
		if err := ctx.Err(); err != nil {
			return err
		}
		return s.Store.InTx(saved, func(tx *repository.Store) error {
			if _, err := tx.LockDeployment(saved, m.DeploymentID); err != nil {
				return err
			}
			ok, err := tx.CommitMove(saved, m)
			if err == nil && !ok {
				err = errors.New("the deployment changed during the move")
			}
			return err
		})
	}
	switchErr := s.Executor.SwitchMove(ctx, live, plan, commit, log)
	settled := context.WithoutCancel(parent)
	now, err := s.Store.MoveByID(settled, m.ID)
	if err != nil {
		// RecoverMoves or the next round decides from what was saved.
		return errors.Join(switchErr, err)
	}
	if now.Status == domain.MoveOpening {
		return s.openMove(parent, now, &live)
	}
	if switchErr == nil {
		switchErr = errors.New("the switch was not saved")
	}
	code := moveOther
	var known *orchestrator.MoveError
	if errors.As(switchErr, &known) {
		code = known.Code
	}
	if errors.Is(switchErr, context.DeadlineExceeded) && !m.AllowLongPause {
		code = moveLongPause
	}
	if parent.Err() != nil {
		code, switchErr = moveOther, errors.New("the Hey Cloud API was restarted during the move; start it again")
	}
	if err := s.Store.NoteMoveError(settled, m.ID, code, shorten(switchErr.Error(), 1000)); err != nil {
		slog.Error("cannot save why a move failed", "move_id", m.ID, "error", err)
	}
	log(domain.LevelWarn, "the switch failed, going back to the old node: "+switchErr.Error(), false)
	if _, err := s.Store.SetMoveStatus(settled, m.ID, domain.MoveSwitching, domain.MoveReverting); err != nil {
		return err
	}
	if now, err = s.Store.MoveByID(settled, m.ID); err != nil {
		return err
	}
	return s.revertMove(parent, now)
}

// revertMove brings the service back on the old node, and repeats that until it
// works. Nobody used the new node yet.
func (s *Deployments) revertMove(parent context.Context, m domain.Move) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), settleTimeout)
	defer cancel()
	d, err := s.Store.DeploymentByID(ctx, m.DeploymentID)
	if err != nil {
		return err
	}
	live, err := s.liveMove(ctx, m, d)
	if err != nil {
		return err
	}
	log := s.moveLog(ctx, m, m.FromNodeID)
	if err := s.Executor.RevertMove(ctx, live, log); err != nil {
		s.logTrouble(m, log, "the service could not be started on the old node again, trying again: "+err.Error())
		return err
	}
	s.clearNewNode(ctx, m, live)
	cause := &orchestrator.MoveError{Code: m.ErrorCode, Err: errors.New(m.Error)}
	if m.Error == "" {
		cause = &orchestrator.MoveError{Code: moveOther, Err: errors.New("the Hey Cloud API was restarted during the move; start it again")}
	}
	return s.dropMove(ctx, m, domain.MoveReverting, cause)
}

// openMove lets visitors in on the new node, and repeats that until it works:
// the new node is the only one that may change data now. live is nil after a
// restart.
func (s *Deployments) openMove(parent context.Context, m domain.Move, live *orchestrator.Move) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), settleTimeout)
	defer cancel()
	d, err := s.Store.DeploymentByID(ctx, m.DeploymentID)
	if err != nil {
		return err
	}
	if live == nil {
		found, err := s.liveMove(ctx, m, d)
		if err != nil {
			return err
		}
		live = &found
	}
	log := s.moveLog(ctx, m, m.ToNodeID)
	if err := s.Executor.OpenMove(ctx, *live, log); err != nil {
		s.logTrouble(m, log, "the new node has the service but does not let visitors in, trying again: "+err.Error())
		return err
	}
	if err := s.Store.MoveOpened(ctx, m.ID); err != nil {
		return err
	}
	node, err := s.Store.NodeByID(ctx, *m.ToNodeID)
	if err != nil {
		return err
	}
	// Only for visitors with the old address, so a problem there can wait.
	s.startRelay(ctx, m, *live)
	s.pointSubdomain(ctx, d, node, log)
	s.logger(ctx, d.ID, m.ToNodeID, domain.ActionMigrate)(domain.LevelInfo, noun(d)+" sudah pindah ke server lain. Semua data ikut pindah.", true)
	s.recheckDatabases()
	s.RecheckFiles()
	if err := s.checkRelay(ctx, m); err != nil {
		slog.Error("cannot check the domain of a moved service", "deployment_id", d.ID, "error", err)
	}
	return nil
}

// startRelay leaves keep_until empty when it fails, and then CheckRelays tries
// again.
func (s *Deployments) startRelay(ctx context.Context, m domain.Move, live orchestrator.Move) {
	log := s.moveLog(ctx, m, m.FromNodeID)
	err := s.Executor.Relay(ctx, live, log)
	if err == nil {
		err = s.Store.RelayStarted(ctx, m.ID, time.Now().Add(keepOldCopy).UnixMilli())
	}
	if err != nil {
		log(domain.LevelWarn, "the old node does not forward visitors yet, trying again: "+err.Error(), false)
		return
	}
	log(domain.LevelInfo, "the old node forwards visitors, and keeps its copy for at least a day", false)
}

// updateRelay repeats a change of the hostnames or the access list on the node
// that still forwards visitors.
func (s *Deployments) updateRelay(ctx context.Context, d domain.Deployment, site orchestrator.Site, log orchestrator.LogFunc) error {
	m, err := s.Store.OpenMove(ctx, d.ID)
	if errors.Is(err, sql.ErrNoRows) || err == nil && m.Status != domain.MoveRelaying {
		return nil
	}
	if err != nil {
		return err
	}
	live, err := s.liveMove(ctx, m, d)
	if err != nil {
		return err
	}
	live.Site = site
	if err := s.Executor.Relay(ctx, live, log); err != nil {
		return fmt.Errorf("update the old node, which still forwards visitors: %w", err)
	}
	return nil
}

// CheckRelays ends the forwarding once nobody needs it.
func (s *Deployments) CheckRelays(ctx context.Context) error {
	moves, err := s.Store.Relaying(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, m := range moves {
		if err := s.checkRelay(ctx, m); err != nil {
			errs = append(errs, fmt.Errorf("move %d: %w", m.ID, err))
			continue
		}
		if m, err = s.Store.MoveByID(ctx, m.ID); err != nil {
			return err
		}
		if m.Status != domain.MoveRelaying || m.KeepUntil != nil && (m.DomainOnOld || *m.KeepUntil > repository.Now()) {
			continue
		}
		value, _ := s.locks.LoadOrStore(m.DeploymentID, &sync.Mutex{})
		if mu := value.(*sync.Mutex); mu.TryLock() {
			if m.KeepUntil == nil {
				err = s.retryRelay(ctx, m)
			} else {
				err = s.endRelay(ctx, m, false)
			}
			mu.Unlock()
			if err != nil {
				errs = append(errs, fmt.Errorf("move %d: %w", m.ID, err))
			}
		}
	}
	return errors.Join(errs...)
}

func (s *Deployments) retryRelay(ctx context.Context, m domain.Move) error {
	d, err := s.Store.DeploymentByID(ctx, m.DeploymentID)
	if err != nil {
		return err
	}
	live, err := s.liveMove(ctx, m, d)
	if err != nil {
		return err
	}
	s.startRelay(ctx, m, live)
	return nil
}

// checkRelay looks whether a custom domain still leads to the old node. That is
// an A record, which only the client can change, so they are told once.
func (s *Deployments) checkRelay(ctx context.Context, m domain.Move) error {
	d, err := s.Store.DeploymentByID(ctx, m.DeploymentID)
	if err != nil {
		return err
	}
	onOld := false
	if d.CustomDomain != nil && d.DomainState == domain.DomainConnected && d.NodeID != nil {
		node, err := s.Store.NodeByID(ctx, *d.NodeID)
		if err != nil {
			return err
		}
		state, err := s.domainStateOf(ctx, d, node.IPAddress)
		if err != nil {
			return err // DNS did not answer, which says nothing
		}
		onOld = state != domain.DomainConnected
		if onOld && !m.DomainOnOld {
			err := s.Store.InTx(ctx, func(tx *repository.Store) error {
				return s.Mail.domainOnOldServer(ctx, tx, d, m.ID, node.IPAddress)
			})
			if err != nil {
				return err
			}
			s.logger(ctx, d.ID, d.NodeID, domain.ActionMigrate)(domain.LevelWarn,
				noun(d)+" pindah server. Jika domain Anda memakai A record, perbarui ke alamat IP yang baru.", true)
		}
	}
	if onOld == m.DomainOnOld {
		return nil
	}
	return s.Store.SetDomainOnOld(ctx, m.ID, onOld)
}

// endRelay removes the old copy. With force, a node that is gone only leaves a
// warning.
func (s *Deployments) endRelay(parent context.Context, m domain.Move, force bool) error {
	ctx, cancel := context.WithTimeout(parent, actionTimeout)
	defer cancel()
	d, err := s.Store.DeploymentByID(ctx, m.DeploymentID)
	if err != nil {
		return err
	}
	if m.FromNodeID == nil || d.NodeID == nil || *d.NodeID == *m.FromNodeID {
		return errors.New("the old node is the one that serves now, so its copy stays")
	}
	log := s.moveLog(ctx, m, m.FromNodeID)
	_, target, err := s.target(ctx, *m.FromNodeID)
	if err == nil {
		err = s.Executor.Teardown(ctx, target, orchestrator.Site{DeploymentID: d.ID, Template: d.TemplateType}, log)
	}
	if err != nil && (!force || parent.Err() != nil) {
		return fmt.Errorf("remove the old copy: %w", err)
	}
	if err != nil {
		log(domain.LevelWarn, fmt.Sprintf("the old node was not cleaned up, remove /opt/heycloud/sites/%d there by hand: %v", d.ID, err), false)
	}
	saved := context.WithoutCancel(parent)
	err = s.Store.InTx(saved, func(tx *repository.Store) error {
		ended, err := tx.EndMove(saved, m.ID, domain.MoveRelaying, domain.MoveDone)
		if err != nil || !ended {
			return err
		}
		return tx.ReleaseSlot(saved, *m.FromNodeID)
	})
	if err != nil {
		return err
	}
	log(domain.LevelInfo, "the copy on the old node was removed", false)
	// Without the old node, a domain that leads there waits for the client.
	s.recheckMovedDomain(saved, d)
	s.wakeDomain(d.ID)
	return nil
}

// endRelayOf makes room for another move. The caller holds the lock.
func (s *Deployments) endRelayOf(ctx context.Context, deploymentID int64) error {
	m, err := s.Store.OpenMove(ctx, deploymentID)
	if errors.Is(err, sql.ErrNoRows) || err == nil && m.Status != domain.MoveRelaying {
		return nil
	}
	if err != nil {
		return err
	}
	return s.endRelay(ctx, m, true)
}

// CancelMove works as long as the old node serves. The service does not notice.
func (s *Deployments) CancelMove(ctx context.Context, deploymentID int64) error {
	m, err := s.Store.OpenMove(ctx, deploymentID)
	if err != nil {
		return orNotFound(err, "move")
	}
	ok, err := s.Store.RequestMoveCancel(ctx, m.ID)
	if err != nil {
		return err
	}
	if !ok {
		return domain.E(domain.KindConflict, "move_not_cancellable", "the service is switching to the new node already")
	}
	if cancel, running := s.cancelMoves.Load(m.ID); running {
		cancel.(context.CancelCauseFunc)(errMoveCancelled)
	}
	recheck(s.movesDue)
	return nil
}

// FinishMove removes the old copy now. Visitors who still use the old address
// then no longer reach the service.
func (s *Deployments) FinishMove(ctx context.Context, deploymentID int64) error {
	m, err := s.Store.OpenMove(ctx, deploymentID)
	if err != nil {
		return orNotFound(err, "move")
	}
	ok, err := s.Store.RequestMoveFinish(ctx, m.ID)
	if err != nil {
		return err
	}
	if !ok {
		return domain.E(domain.KindConflict, "move_running", "the move is not at that point yet")
	}
	recheck(s.movesDue)
	return nil
}
