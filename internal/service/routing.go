package service

import (
	"context"

	"github.com/rendratry/heycloud-backend/internal/domain"
	"github.com/rendratry/heycloud-backend/internal/repository"
)

// autoAssign takes a slot on the least loaded node that carries the tag. It
// never falls back to another tag, since tags express promises such as
// "hosted in Indonesia".
func autoAssign(ctx context.Context, tx *repository.Store, deploymentID int64, tag string) (int64, error) {
	ids, err := tx.RoutingCandidates(ctx, tag)
	if err != nil {
		return 0, err
	}
	for _, id := range ids {
		ok, err := tx.ReserveSlot(ctx, id)
		if err != nil {
			return 0, err
		}
		if ok {
			return id, tx.SetDeploymentNodes(ctx, deploymentID, &id, nil)
		}
	}
	if tag == "" {
		return 0, domain.E(domain.KindConflict, "no_node_available", "no active node has free capacity")
	}
	return 0, domain.E(domain.KindConflict, "no_node_available", "no active node tagged %q has free capacity", tag)
}

// AssignNode is the superadmin override. Active sites start migrating at once;
// for the others the choice applies to the next provisioning run.
func (s *Deployments) AssignNode(ctx context.Context, id, nodeID int64) error {
	migrate := false
	err := s.Store.InTx(ctx, func(tx *repository.Store) error {
		d, err := tx.LockDeployment(ctx, id)
		if err != nil {
			return orNotFound(err, "deployment")
		}
		switch d.Status {
		case domain.StatusPendingPayment, domain.StatusQueued, domain.StatusFailed, domain.StatusActive:
		default:
			return domain.E(domain.KindConflict, "invalid_state", "a %s deployment cannot change node", d.Status)
		}
		changed, err := changeNode(ctx, tx, d, nodeID)
		if err != nil || !changed {
			return err
		}
		if err := tx.DropRestore(ctx, id, nodeID); err != nil {
			return err
		}
		if d.Status == domain.StatusActive {
			migrate = true
			_, err = tx.Transition(ctx, id, domain.StatusActive, domain.StatusQueued)
		}
		return err
	})
	if err == nil && migrate {
		s.wake(id)
	}
	return err
}

// changeNode reserves a slot on the node and plans the move of a locked
// deployment. It reports false when the deployment is already there.
func changeNode(ctx context.Context, tx *repository.Store, d domain.Deployment, nodeID int64) (bool, error) {
	if _, err := tx.NodeByID(ctx, nodeID); err != nil {
		return false, orNotFound(err, "node")
	}
	if d.NodeID != nil && *d.NodeID == nodeID {
		return false, nil
	}
	previous := d.NodeID
	switch {
	case d.PreviousNodeID != nil && *d.PreviousNodeID == nodeID:
		// Reverting a failed migration: both slots are already held.
	case d.PreviousNodeID != nil:
		return false, domain.E(domain.KindConflict, "migration_pending", "finish or revert the current migration first")
	default:
		ok, err := tx.ReserveSlot(ctx, nodeID)
		if err != nil {
			return false, err
		}
		if !ok {
			return false, domain.E(domain.KindConflict, "node_unavailable", "the node is not active, not set up yet or has no free capacity")
		}
		if d.Status == domain.StatusPendingPayment && d.NodeID != nil {
			// Nothing was deployed there yet, so there is nothing to clean up.
			if err := tx.ReleaseSlot(ctx, *d.NodeID); err != nil {
				return false, err
			}
			previous = nil
		}
	}
	return true, tx.SetDeploymentNodes(ctx, d.ID, &nodeID, previous)
}
