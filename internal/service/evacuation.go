package service

import (
	"context"
	"database/sql"
	"errors"

	"github.com/rendratry/heycloud-backend/internal/domain"
	"github.com/rendratry/heycloud-backend/internal/repository"
)

// Emptying a node is a live move of every service on it. Nothing else is
// stored, so what is left to do always follows from the services themselves.

const (
	// EvacuationReady services run on the node and can move.
	EvacuationReady = "ready"
	// EvacuationUnpaid orders have a place on the node and nothing installed.
	EvacuationUnpaid  = "unpaid"
	EvacuationMoving  = "moving"
	EvacuationForward = "forwarding"
	// EvacuationArriving services came from a node that still forwards to this one.
	EvacuationArriving = "arriving"
	EvacuationBusy     = "busy"
	// EvacuationBroken services have to be repaired, or installed elsewhere, by hand.
	EvacuationBroken = "broken"
)

type EvacuationItem struct {
	repository.DeploymentRow
	State string
	// Move is the latest one away from the node, nil when there was none.
	Move *repository.MoveRow
}

// Evacuation lists what still needs the node. It is empty when the server can
// be switched off.
func (s *Deployments) Evacuation(ctx context.Context, nodeID int64) ([]EvacuationItem, error) {
	if _, err := s.Store.NodeByID(ctx, nodeID); err != nil {
		return nil, orNotFound(err, "node")
	}
	rows, err := s.Store.OnNode(ctx, nodeID)
	if err != nil {
		return nil, err
	}
	ids := make([]int64, len(rows))
	for i, d := range rows {
		ids[i] = d.ID
	}
	moves, err := s.Store.LatestMoves(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make([]EvacuationItem, len(rows))
	for i, d := range rows {
		out[i] = EvacuationItem{DeploymentRow: d}
		m, found := moves[d.ID]
		leaves := found && m.FromNodeID != nil && *m.FromNodeID == nodeID
		if leaves {
			out[i].Move = &m
		}
		out[i].State = evacuationState(d.Deployment, m, leaves)
	}
	return out, nil
}

func evacuationState(d domain.Deployment, m repository.MoveRow, leaves bool) string {
	switch {
	case m.OpenDeployment != nil && !leaves:
		return EvacuationArriving
	case m.OpenDeployment != nil && m.Status == domain.MoveRelaying:
		return EvacuationForward
	case m.OpenDeployment != nil:
		return EvacuationMoving
	case d.Status == domain.StatusFailed:
		return EvacuationBroken
	case d.PreviousNodeID != nil:
		return EvacuationBusy
	case d.Status == domain.StatusPendingPayment:
		return EvacuationUnpaid
	case d.Status == domain.StatusActive || d.Status == domain.StatusSuspended:
		return EvacuationReady
	}
	return EvacuationBusy
}

// Evacuate moves every service that can move, to one node or to the least
// loaded ones with the right tag. The node takes no new services from then on.
// It can be called again for those that were left out or failed. noRoom counts
// the services that fit on no other node.
func (s *Deployments) Evacuate(ctx context.Context, nodeID, by int64, target *int64, allowLongPause bool) (started, noRoom int, err error) {
	items, err := s.Evacuation(ctx, nodeID)
	if err != nil {
		return 0, 0, err
	}
	if target != nil {
		n, err := s.Store.NodeByID(ctx, *target)
		if err != nil {
			return 0, 0, orNotFound(err, "node")
		}
		if n.ID == nodeID || n.Status != domain.NodeActive || !n.IsPrepared {
			return 0, 0, domain.E(domain.KindConflict, "node_unavailable", "the target is this node, not active, not set up yet or has no free capacity")
		}
	}
	if err := s.Store.StopPlacing(ctx, nodeID); err != nil {
		return 0, 0, err
	}
	defer recheck(s.movesDue)
	for _, item := range items {
		if item.State != EvacuationReady && item.State != EvacuationUnpaid {
			continue
		}
		found, err := s.sendAway(ctx, item.ID, nodeID, by, target, allowLongPause)
		if err != nil {
			return started, noRoom, err
		}
		if found {
			started++
		} else {
			noRoom++
		}
	}
	return started, noRoom, nil
}

// sendAway reports false when no node can take the service.
func (s *Deployments) sendAway(ctx context.Context, id, nodeID, by int64, target *int64, allowLongPause bool) (bool, error) {
	nodes, err := s.Store.Nodes(ctx)
	if err != nil {
		return false, err
	}
	d, err := s.Store.DeploymentByID(ctx, id)
	if err != nil {
		return false, err
	}
	pkg, err := s.Store.PackageByID(ctx, d.PackageID)
	if err != nil {
		return false, err
	}
	database, err := s.databaseLimits(ctx, d)
	if err != nil {
		return false, err
	}
	if target != nil {
		// Staff chose it, whatever its tags say.
		pkg.TargetNodeTag = ""
	}
	_, candidates := placement(nodes, d, pkg, pkg, database)
	for _, to := range candidates {
		if target != nil && to != *target {
			continue
		}
		err := s.Store.InTx(ctx, func(tx *repository.Store) error {
			d, err := tx.LockDeployment(ctx, id)
			if err != nil {
				return err
			}
			if d.NodeID == nil || *d.NodeID != nodeID {
				return nil // It left in the meantime.
			}
			switch d.Status {
			case domain.StatusActive, domain.StatusSuspended:
				_, err = planMove(ctx, tx, d, to, by, allowLongPause)
			case domain.StatusPendingPayment:
				_, err = changeNode(ctx, tx, d, to)
			}
			return err
		})
		var known *domain.Error
		if errors.As(err, &known) && known.Code == "node_unavailable" {
			continue // Someone else took the last place.
		}
		if errors.As(err, &known) && known.Code == "migration_pending" {
			return true, nil // Another admin was faster.
		}
		return err == nil, err
	}
	return false, nil
}

// databaseLimits is nil when the service has no database next to it.
func (s *Deployments) databaseLimits(ctx context.Context, d domain.Deployment) (*domain.PackageFeatures, error) {
	db, err := s.Store.DatabaseOf(ctx, d.ID)
	if errors.Is(err, sql.ErrNoRows) || err == nil && (d.IsDatabase() || db.Status == domain.DatabasePendingPayment) {
		return nil, nil
	}
	return &db.Features, err
}

// CancelEvacuation stops the moves that did not switch yet. Services that
// already moved stay on their new node.
func (s *Deployments) CancelEvacuation(ctx context.Context, nodeID int64) error {
	return s.eachMove(ctx, nodeID, EvacuationMoving, s.CancelMove)
}

// FinishEvacuation removes every old copy now.
func (s *Deployments) FinishEvacuation(ctx context.Context, nodeID int64) error {
	return s.eachMove(ctx, nodeID, EvacuationForward, s.FinishMove)
}

func (s *Deployments) eachMove(ctx context.Context, nodeID int64, state string, change func(ctx context.Context, deploymentID int64) error) error {
	items, err := s.Evacuation(ctx, nodeID)
	if err != nil {
		return err
	}
	for _, item := range items {
		if item.State != state {
			continue
		}
		var known *domain.Error
		// One that got further in the meantime is left alone.
		if err := change(ctx, item.ID); err != nil && !errors.As(err, &known) {
			return err
		}
	}
	return nil
}
