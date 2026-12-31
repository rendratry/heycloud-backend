package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rendratry/heycloud-backend/internal/domain"
	"github.com/rendratry/heycloud-backend/internal/orchestrator"
)

const (
	setupTimeout = 25 * time.Minute
	setupWorkers = 3
)

var errSetupReplaced = errors.New("the node was changed during its setup")

// setupRun lets a newer request stop the running setup of the same node.
type setupRun struct {
	mu     sync.Mutex // held while a setup runs
	cancel atomic.Pointer[context.CancelCauseFunc]
}

// Start prepares queued nodes in the background until ctx is cancelled. Like
// deployments, the queue lives in MySQL.
func (s *Nodes) Start(ctx context.Context) error {
	s.setups = make(chan int64, 256)
	if err := s.Store.RequeueInterruptedSetups(ctx); err != nil {
		return err
	}
	for range setupWorkers {
		s.wg.Go(func() {
			for {
				select {
				case <-ctx.Done():
					return
				case id := <-s.setups:
					s.setup(ctx, id)
				}
			}
		})
	}
	s.wg.Go(func() {
		every(ctx, pickupInterval, func(ctx context.Context) error {
			ids, err := s.Store.QueuedSetups(ctx)
			for _, id := range ids {
				s.wakeSetup(id)
			}
			return err
		})
	})
	return nil
}

func (s *Nodes) Wait() { s.wg.Wait() }

func (s *Nodes) wakeSetup(id int64) {
	select {
	case s.setups <- id:
	default: // the ticker finds it again
	}
}

func (s *Nodes) run(id int64) *setupRun {
	v, _ := s.running.LoadOrStore(id, &setupRun{})
	return v.(*setupRun)
}

func (s *Nodes) queueSetup(ctx context.Context, id int64, unprepared bool) error {
	if err := s.Store.QueueSetup(ctx, id, unprepared); err != nil {
		return err
	}
	if cancel := s.run(id).cancel.Load(); cancel != nil {
		(*cancel)(errSetupReplaced)
	}
	s.wakeSetup(id)
	return nil
}

// RequestSetup prepares a node again, for example to repair or update it.
func (s *Nodes) RequestSetup(ctx context.Context, id int64) error {
	n, err := s.Get(ctx, id)
	if err != nil {
		return err
	}
	if n.SetupStatus == domain.SetupQueued || n.SetupStatus == domain.SetupRunning {
		return domain.E(domain.KindConflict, "setup_running", "this node is already being set up")
	}
	return s.queueSetup(ctx, id, false)
}

func (s *Nodes) setup(parent context.Context, id int64) {
	run := s.run(id)
	run.mu.Lock()
	defer run.mu.Unlock()
	ctx, stop := context.WithCancelCause(parent)
	defer stop(nil)
	run.cancel.Store(&stop)
	defer run.cancel.Store(nil)

	claimed, err := s.Store.SetSetup(ctx, id, domain.SetupQueued, domain.SetupRunning, "")
	if err != nil || !claimed {
		if err != nil && ctx.Err() == nil {
			slog.Error("cannot claim node setup", "node_id", id, "error", err)
		}
		return
	}
	log := func(level, message string) {
		if r := []rune(message); len(r) > 2000 {
			message = string(r[:2000])
		}
		// A deleted node takes its log with it, so a failure here is no problem.
		if err := s.Store.AddNodeLog(context.WithoutCancel(ctx), &domain.NodeLog{NodeID: id, Level: level, Message: message}); err != nil {
			slog.Warn("cannot save node log", "node_id", id, "error", err)
		}
	}
	err = s.runSetup(ctx, id, log)
	to, reason := domain.SetupReady, ""
	switch {
	case err == nil:
		log(domain.LevelInfo, "Server siap menerima website")
	case context.Cause(ctx) == errSetupReplaced:
		// Usually queued already, unless this run was the one that claimed it.
		to = domain.SetupQueued
	case parent.Err() != nil:
		to = domain.SetupQueued
		log(domain.LevelWarn, "Terhenti karena API dimulai ulang, akan dilanjutkan")
	default:
		to, reason = domain.SetupFailed, err.Error()
		if r := []rune(reason); len(r) > 1000 {
			reason = string(r[:1000])
		}
		log(domain.LevelError, reason)
	}
	if _, err := s.Store.SetSetup(context.WithoutCancel(ctx), id, domain.SetupRunning, to, reason); err != nil {
		slog.Error("cannot save node setup", "node_id", id, "error", err)
	}
}

func (s *Nodes) runSetup(ctx context.Context, id int64, log orchestrator.SetupLog) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("internal error: %v", p)
		}
	}()
	n, err := s.Get(ctx, id)
	if err != nil {
		return err
	}
	target, err := s.Target(ctx, n)
	if err != nil {
		return err
	}
	limited, cancel := context.WithTimeout(ctx, setupTimeout)
	defer cancel()
	if err := s.Monitor.Setup(limited, target, log); err != nil {
		return err
	}
	// The first connection may just have pinned the host key.
	result, err := s.Test(ctx, id)
	if err == nil && !result.OK {
		err = errors.New(result.Error)
	}
	return err
}
