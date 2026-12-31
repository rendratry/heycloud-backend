package repository

import (
	"context"

	"github.com/rendratry/heycloud-backend/internal/domain"
)

func (s *Store) CreateNode(ctx context.Context, n *domain.Node) (err error) {
	n.CreatedAt = Now()
	n.UpdatedAt = n.CreatedAt
	n.ID, err = s.insert(ctx, `INSERT INTO vps_nodes
		(name, provider, region, ip_address, ssh_port, ssh_user, auth_type, encrypted_credential, max_deployments,
		 cpu_cores, ram_mb, disk_gb, status, setup_status, is_prepared, tags, created_at, updated_at)
		VALUES (:name, :provider, :region, :ip_address, :ssh_port, :ssh_user, :auth_type, :encrypted_credential, :max_deployments,
		 :cpu_cores, :ram_mb, :disk_gb, :status, :setup_status, :is_prepared, :tags, :created_at, :updated_at)`, n)
	return err
}

// UpdateNode saves the admin-editable fields. current_deployments is left out
// because only ReserveSlot and ReleaseSlot may change it.
func (s *Store) UpdateNode(ctx context.Context, n *domain.Node) error {
	_, err := s.exec(ctx, `UPDATE vps_nodes SET name = ?, provider = ?, region = ?, ip_address = ?, ssh_port = ?,
		ssh_user = ?, auth_type = ?, encrypted_credential = ?, ssh_host_key = ?, max_deployments = ?, tags = ?, updated_at = ?,
		status = CASE WHEN ? IN ('active','full') THEN IF(current_deployments >= max_deployments, 'full', 'active') ELSE ? END
		WHERE id = ?`,
		n.Name, n.Provider, n.Region, n.IPAddress, n.SSHPort, n.SSHUser, n.AuthType, n.EncryptedCredential, n.SSHHostKey,
		n.MaxDeployments, n.Tags, Now(), n.Status, n.Status, n.ID)
	return err
}

func (s *Store) DeleteNode(ctx context.Context, id int64) (bool, error) {
	n, err := s.exec(ctx, `DELETE FROM vps_nodes WHERE id = ?`, id)
	return n > 0, err
}

func (s *Store) NodeByID(ctx context.Context, id int64) (n domain.Node, err error) {
	return n, s.get(ctx, &n, `SELECT * FROM vps_nodes WHERE id = ?`, id)
}

func (s *Store) Nodes(ctx context.Context) ([]domain.Node, error) {
	out := []domain.Node{}
	return out, s.list(ctx, &out, `SELECT * FROM vps_nodes ORDER BY id`)
}

// RoutingCandidates lists nodes with free capacity, least loaded first. An
// empty tag matches every node.
func (s *Store) RoutingCandidates(ctx context.Context, tag string) (ids []int64, err error) {
	return ids, s.list(ctx, &ids, `SELECT id FROM vps_nodes
		WHERE status = 'active' AND is_prepared AND current_deployments < max_deployments
		  AND (? = '' OR JSON_CONTAINS(tags, JSON_QUOTE(?)))
		ORDER BY current_deployments / max_deployments, id`, tag, tag)
}

// ReserveSlot atomically takes one deployment slot. It returns false when the
// node is not active, not prepared or has no room. MySQL applies SET clauses left to right,
// so the status check sees the incremented counter.
func (s *Store) ReserveSlot(ctx context.Context, id int64) (bool, error) {
	n, err := s.exec(ctx, `UPDATE vps_nodes SET current_deployments = current_deployments + 1,
		status = IF(current_deployments >= max_deployments, 'full', status), updated_at = ?
		WHERE id = ? AND status = 'active' AND is_prepared AND current_deployments < max_deployments`, Now(), id)
	return n > 0, err
}

func (s *Store) ReleaseSlot(ctx context.Context, id int64) error {
	_, err := s.exec(ctx, `UPDATE vps_nodes SET current_deployments = current_deployments - 1,
		status = IF(status = 'full' AND current_deployments < max_deployments, 'active', status), updated_at = ?
		WHERE id = ? AND current_deployments > 0`, Now(), id)
	return err
}

// PinHostKey stores the key seen on first contact and never replaces one.
func (s *Store) PinHostKey(ctx context.Context, id int64, key string) error {
	_, err := s.exec(ctx, `UPDATE vps_nodes SET ssh_host_key = ? WHERE id = ? AND ssh_host_key IS NULL`, key, id)
	return err
}

func (s *Store) TouchNode(ctx context.Context, id int64) error {
	_, err := s.exec(ctx, `UPDATE vps_nodes SET last_checked_at = ? WHERE id = ?`, Now(), id)
	return err
}

func (s *Store) SaveNodeSpecs(ctx context.Context, id int64, cpu, ramMB, diskGB int) error {
	now := Now()
	_, err := s.exec(ctx, `UPDATE vps_nodes SET cpu_cores = ?, ram_mb = ?, disk_gb = ?, last_checked_at = ?, updated_at = ? WHERE id = ?`,
		cpu, ramMB, diskGB, now, now, id)
	return err
}

// QueueSetup asks for a setup. unprepared also stops new sites from being
// placed there, for a server that may be another one than before.
func (s *Store) QueueSetup(ctx context.Context, id int64, unprepared bool) error {
	_, err := s.exec(ctx, `UPDATE vps_nodes SET setup_status = 'queued', setup_error = '', is_prepared = is_prepared AND NOT ?, updated_at = ?
		WHERE id = ?`, unprepared, Now(), id)
	return err
}

// SetSetup is a compare-and-set, like Transition for deployments.
func (s *Store) SetSetup(ctx context.Context, id int64, from, to, reason string) (bool, error) {
	n, err := s.exec(ctx, `UPDATE vps_nodes SET setup_status = ?, setup_error = ?, is_prepared = is_prepared OR ? = 'ready', updated_at = ?
		WHERE id = ? AND setup_status = ?`, to, reason, to, Now(), id, from)
	return n > 0, err
}

func (s *Store) QueuedSetups(ctx context.Context) (ids []int64, err error) {
	return ids, s.list(ctx, &ids, `SELECT id FROM vps_nodes WHERE setup_status = 'queued' ORDER BY id`)
}

func (s *Store) RequeueInterruptedSetups(ctx context.Context) error {
	_, err := s.exec(ctx, `UPDATE vps_nodes SET setup_status = 'queued', updated_at = ? WHERE setup_status = 'running'`, Now())
	return err
}

func (s *Store) AddNodeLog(ctx context.Context, l *domain.NodeLog) (err error) {
	l.CreatedAt = Now()
	l.ID, err = s.insert(ctx, `INSERT INTO node_logs (vps_node_id, level, message, created_at)
		VALUES (:vps_node_id, :level, :message, :created_at)`, l)
	return err
}

func (s *Store) NodeLogs(ctx context.Context, id, afterID int64, limit int) ([]domain.NodeLog, error) {
	out := []domain.NodeLog{}
	return out, s.list(ctx, &out, `SELECT * FROM node_logs WHERE vps_node_id = ? AND id > ? ORDER BY id LIMIT ?`, id, afterID, limit)
}
