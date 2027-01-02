package repository

import (
	"context"
	"database/sql"
	"errors"

	"github.com/rendratry/heycloud-backend/internal/domain"
)

// MoveRow adds the nodes that the console shows.
type MoveRow struct {
	domain.Move
	FromName *string `db:"from_name"`
	FromIP   *string `db:"from_ip"`
	ToName   *string `db:"to_name"`
	ToIP     *string `db:"to_ip"`
}

const moveRows = `SELECT m.*, f.name AS from_name, f.ip_address AS from_ip, t.name AS to_name, t.ip_address AS to_ip
	FROM deployment_moves m LEFT JOIN vps_nodes f ON f.id = m.from_node_id LEFT JOIN vps_nodes t ON t.id = m.to_node_id`

func (s *Store) CreateMove(ctx context.Context, m *domain.Move) (err error) {
	m.CreatedAt = Now()
	m.UpdatedAt = m.CreatedAt
	m.ID, err = s.insert(ctx, `INSERT INTO deployment_moves (deployment_id, from_node_id, to_node_id, requested_by, allow_long_pause, created_at, updated_at)
		VALUES (:deployment_id, :from_node_id, :to_node_id, :requested_by, :allow_long_pause, :created_at, :updated_at)`, m)
	return err
}

func (s *Store) MoveByID(ctx context.Context, id int64) (m domain.Move, err error) {
	return m, s.get(ctx, &m, `SELECT * FROM deployment_moves WHERE id = ?`, id)
}

// OpenMove returns sql.ErrNoRows when the deployment has none.
func (s *Store) OpenMove(ctx context.Context, deploymentID int64) (m domain.Move, err error) {
	return m, s.get(ctx, &m, `SELECT * FROM deployment_moves WHERE open_deployment_id = ?`, deploymentID)
}

func (s *Store) HasOpenMove(ctx context.Context, deploymentID int64) (ok bool, err error) {
	return ok, s.get(ctx, &ok, `SELECT EXISTS (SELECT 1 FROM deployment_moves WHERE open_deployment_id = ?)`, deploymentID)
}

// IsMoving reports whether a move works on the deployment now, so that nothing
// else may change it.
func (s *Store) IsMoving(ctx context.Context, deploymentID int64) (ok bool, err error) {
	return ok, s.get(ctx, &ok, `SELECT EXISTS (SELECT 1 FROM deployment_moves WHERE open_deployment_id = ?
		AND status IN ('copying','switching','reverting','opening'))`, deploymentID)
}

// NodeHasMoves reports whether a service comes to the node, or is still
// forwarded by it.
func (s *Store) NodeHasMoves(ctx context.Context, nodeID int64) (ok bool, err error) {
	return ok, s.get(ctx, &ok, `SELECT EXISTS (SELECT 1 FROM deployment_moves WHERE open_deployment_id IS NOT NULL AND ? IN (from_node_id, to_node_id))`, nodeID)
}

// RelayIP is the address of the node that still forwards visitors of the
// deployment, or empty.
func (s *Store) RelayIP(ctx context.Context, deploymentID int64) (ip string, err error) {
	err = s.get(ctx, &ip, `SELECT n.ip_address FROM deployment_moves m JOIN vps_nodes n ON n.id = m.from_node_id
		WHERE m.open_deployment_id = ? AND m.status = 'relaying'`, deploymentID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return ip, err
}

// LatestMoves returns the newest move of each deployment that has one.
func (s *Store) LatestMoves(ctx context.Context, deploymentIDs []int64) (map[int64]MoveRow, error) {
	out := map[int64]MoveRow{}
	if len(deploymentIDs) == 0 {
		return out, nil
	}
	query, args, err := in(moveRows+` WHERE m.id IN (SELECT MAX(id) FROM deployment_moves WHERE deployment_id IN (?) GROUP BY deployment_id)`, deploymentIDs)
	if err != nil {
		return nil, err
	}
	var rows []MoveRow
	err = s.list(ctx, &rows, query, args...)
	for _, r := range rows {
		out[r.DeploymentID] = r
	}
	return out, err
}

// OnNode lists the services that a node still has work for: those that run
// there, and those that left while it forwards their visitors.
func (s *Store) OnNode(ctx context.Context, nodeID int64) ([]DeploymentRow, error) {
	out := []DeploymentRow{}
	return out, s.list(ctx, &out, deploymentRows+` WHERE d.status <> 'cancelled' AND (? IN (d.vps_node_id, d.previous_node_id)
		OR EXISTS (SELECT 1 FROM deployment_moves m WHERE m.open_deployment_id = d.id AND m.from_node_id = ?)) ORDER BY d.id`, nodeID, nodeID)
}

// StopPlacing keeps new services away from a node that is being emptied.
func (s *Store) StopPlacing(ctx context.Context, nodeID int64) error {
	_, err := s.exec(ctx, `UPDATE vps_nodes SET status = 'maintenance', updated_at = ? WHERE id = ? AND status <> 'offline'`, Now(), nodeID)
	return err
}

// MovesToRun lists the moves with something to do. Services that are not
// reachable while they wait come first.
func (s *Store) MovesToRun(ctx context.Context) (ids []int64, err error) {
	return ids, s.list(ctx, &ids, `SELECT id FROM deployment_moves WHERE status IN ('queued','reverting','opening') OR status = 'relaying' AND finish_requested
		ORDER BY status = 'opening' DESC, status = 'reverting' DESC, id`)
}

func (s *Store) Relaying(ctx context.Context) (out []domain.Move, err error) {
	return out, s.list(ctx, &out, `SELECT * FROM deployment_moves WHERE status = 'relaying' ORDER BY id`)
}

// RecoverMoves sorts out what a previous process did not finish. Copying starts
// again. After the switch began, only the old node is sure to have everything.
func (s *Store) RecoverMoves(ctx context.Context) error {
	_, err := s.exec(ctx, `UPDATE deployment_moves SET status = IF(status = 'copying', 'queued', 'reverting'), updated_at = ? WHERE status IN ('copying','switching')`, Now())
	return err
}

// SetMoveStatus is a compare-and-set. A move that was cancelled never switches.
func (s *Store) SetMoveStatus(ctx context.Context, id int64, from, to string) (bool, error) {
	n, err := s.exec(ctx, `UPDATE deployment_moves SET status = ?, started_at = IF(? = 'copying', ?, started_at), updated_at = ?
		WHERE id = ? AND status = ? AND NOT (? = 'switching' AND cancel_requested)`, to, to, Now(), Now(), id, from, to)
	return n > 0, err
}

func (s *Store) SaveMovePlan(ctx context.Context, id int64, sizeMB int, estimateMS int64) error {
	_, err := s.exec(ctx, `UPDATE deployment_moves SET size_mb = ?, estimate_ms = ? WHERE id = ?`, sizeMB, estimateMS, id)
	return err
}

func (s *Store) NoteMoveError(ctx context.Context, id int64, code, message string) error {
	_, err := s.exec(ctx, `UPDATE deployment_moves SET error_code = ?, error = ?, updated_at = ? WHERE id = ?`, code, message, Now(), id)
	return err
}

// EndMove closes a move for good.
func (s *Store) EndMove(ctx context.Context, id int64, from, to string) (bool, error) {
	n, err := s.exec(ctx, `UPDATE deployment_moves SET status = ?, finished_at = ?, updated_at = ? WHERE id = ? AND status = ?`, to, Now(), Now(), id, from)
	return n > 0, err
}

// CommitMove makes the new node the home of the deployment and its data. It
// must run inside InTx, and reports false when something else came first.
func (s *Store) CommitMove(ctx context.Context, m domain.Move) (bool, error) {
	now := Now()
	n, err := s.exec(ctx, `UPDATE deployment_moves SET status = 'opening', switched_at = ?, updated_at = ? WHERE id = ? AND status = 'switching'`, now, now, m.ID)
	if err != nil || n == 0 {
		return false, err
	}
	n, err = s.exec(ctx, `UPDATE deployments SET files_node_id = IF(files_node_id = vps_node_id, ?, files_node_id), vps_node_id = ?, updated_at = ?
		WHERE id = ? AND vps_node_id = ?`, m.ToNodeID, m.ToNodeID, now, m.DeploymentID, m.FromNodeID)
	if err != nil || n == 0 {
		return false, err
	}
	_, err = s.exec(ctx, `UPDATE client_databases SET vps_node_id = ?, updated_at = ? WHERE deployment_id = ? AND vps_node_id = ?`, m.ToNodeID, now, m.DeploymentID, m.FromNodeID)
	return err == nil, err
}

func (s *Store) MoveOpened(ctx context.Context, id int64) error {
	_, err := s.exec(ctx, `UPDATE deployment_moves SET status = 'relaying', updated_at = ? WHERE id = ? AND status = 'opening'`, Now(), id)
	return err
}

func (s *Store) RelayStarted(ctx context.Context, id, keepUntil int64) error {
	_, err := s.exec(ctx, `UPDATE deployment_moves SET keep_until = ? WHERE id = ?`, keepUntil, id)
	return err
}

func (s *Store) SaveMovePause(ctx context.Context, id, ms int64) error {
	_, err := s.exec(ctx, `UPDATE deployment_moves SET pause_ms = ? WHERE id = ?`, ms, id)
	return err
}

func (s *Store) SetDomainOnOld(ctx context.Context, id int64, onOld bool) error {
	_, err := s.exec(ctx, `UPDATE deployment_moves SET domain_on_old = ? WHERE id = ?`, onOld, id)
	return err
}

// RequestMoveCancel works until the switch begins.
func (s *Store) RequestMoveCancel(ctx context.Context, id int64) (bool, error) {
	n, err := s.exec(ctx, `UPDATE deployment_moves SET cancel_requested = TRUE, updated_at = ? WHERE id = ? AND status IN ('queued','copying')`, Now(), id)
	return n > 0, err
}

func (s *Store) RequestMoveFinish(ctx context.Context, id int64) (bool, error) {
	n, err := s.exec(ctx, `UPDATE deployment_moves SET finish_requested = TRUE, updated_at = ? WHERE id = ? AND status = 'relaying'`, Now(), id)
	return n > 0, err
}
