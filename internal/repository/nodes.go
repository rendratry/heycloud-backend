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
		 cpu_cores, ram_mb, disk_gb, status, tags, created_at, updated_at)
		VALUES (:name, :provider, :region, :ip_address, :ssh_port, :ssh_user, :auth_type, :encrypted_credential, :max_deployments,
		 :cpu_cores, :ram_mb, :disk_gb, :status, :tags, :created_at, :updated_at)`, n)
	return err
}

func (s *Store) NodeByID(ctx context.Context, id int64) (n domain.Node, err error) {
	return n, s.get(ctx, &n, `SELECT * FROM vps_nodes WHERE id = ?`, id)
}

func (s *Store) Nodes(ctx context.Context) ([]domain.Node, error) {
	out := []domain.Node{}
	return out, s.list(ctx, &out, `SELECT * FROM vps_nodes ORDER BY id`)
}
