package repository

import (
	"context"

	"github.com/rendratry/heycloud-backend/internal/domain"
)

func (s *Store) GitHubApp(ctx context.Context) (a domain.GitHubApp, err error) {
	return a, s.get(ctx, &a, `SELECT app_id, slug, name, owner, client_id, encrypted_secrets, created_at, last_event_at FROM github_app WHERE id = 1`)
}

// CreateGitHubApp fails with IsDuplicate when there is one already.
func (s *Store) CreateGitHubApp(ctx context.Context, a domain.GitHubApp) error {
	_, err := s.exec(ctx, `INSERT INTO github_app (id, app_id, slug, name, owner, client_id, encrypted_secrets, created_at) VALUES (1, ?, ?, ?, ?, ?, ?, ?)`,
		a.AppID, a.Slug, a.Name, a.Owner, a.ClientID, a.EncryptedSecrets, Now())
	return err
}

// DeleteGitHubApp also forgets the accounts, whose tokens belong to the app.
func (s *Store) DeleteGitHubApp(ctx context.Context) error {
	return s.InTx(ctx, func(tx *Store) error {
		if _, err := tx.exec(ctx, `DELETE FROM github_accounts`); err != nil {
			return err
		}
		_, err := tx.exec(ctx, `DELETE FROM github_app`)
		return err
	})
}

// CountGitHub counts connected accounts, and services with a repository of one.
func (s *Store) CountGitHub(ctx context.Context) (accounts, services int, err error) {
	if err := s.get(ctx, &accounts, `SELECT COUNT(*) FROM github_accounts`); err != nil {
		return 0, 0, err
	}
	return accounts, services, s.get(ctx, &services, `SELECT COUNT(*) FROM deployments WHERE github_repo_id IS NOT NULL AND status <> 'cancelled'`)
}

func (s *Store) GitHubEventReceived(ctx context.Context) error {
	_, err := s.exec(ctx, `UPDATE github_app SET last_event_at = ?`, Now())
	return err
}

func (s *Store) GitHubAccount(ctx context.Context, userID int64) (a domain.GitHubAccount, err error) {
	return a, s.get(ctx, &a, `SELECT * FROM github_accounts WHERE user_id = ?`, userID)
}

// LockGitHubAccount must run inside InTx.
func (s *Store) LockGitHubAccount(ctx context.Context, userID int64) (a domain.GitHubAccount, err error) {
	return a, s.get(ctx, &a, `SELECT * FROM github_accounts WHERE user_id = ? FOR UPDATE`, userID)
}

func (s *Store) SaveGitHubAccount(ctx context.Context, a domain.GitHubAccount) error {
	_, err := s.exec(ctx, `REPLACE INTO github_accounts (user_id, github_id, login, encrypted_tokens, created_at) VALUES (?, ?, ?, ?, ?)`,
		a.UserID, a.GitHubID, a.Login, a.EncryptedTokens, Now())
	return err
}

func (s *Store) SaveGitHubTokens(ctx context.Context, userID int64, encrypted string) error {
	_, err := s.exec(ctx, `UPDATE github_accounts SET encrypted_tokens = ? WHERE user_id = ?`, encrypted, userID)
	return err
}

func (s *Store) DeleteGitHubAccount(ctx context.Context, userID int64) error {
	_, err := s.exec(ctx, `DELETE FROM github_accounts WHERE user_id = ?`, userID)
	return err
}

// ForgetGitHubAccount removes an account that withdrew its permission at GitHub.
func (s *Store) ForgetGitHubAccount(ctx context.Context, githubID int64) error {
	_, err := s.exec(ctx, `DELETE FROM github_accounts WHERE github_id = ?`, githubID)
	return err
}

// MarkPushed notes a new commit for every service that follows the branch and
// does not run it yet. Unpaid orders get the newest version anyway.
func (s *Store) MarkPushed(ctx context.Context, repoID int64, branch, commit string) (int64, error) {
	return s.exec(ctx, `UPDATE deployments d JOIN github_accounts a ON a.user_id = d.user_id SET d.pushed_commit = ?
		WHERE d.github_repo_id = ? AND d.git_branch = BINARY ? AND d.auto_deploy AND d.status NOT IN ('pending_payment', 'cancelled')
		AND NOT (d.git_commit <=> ?)`, commit, repoID, branch, commit)
}

// PushedDeployments lists services with a push that can be deployed now.
func (s *Store) PushedDeployments(ctx context.Context) (ids []int64, err error) {
	return ids, s.list(ctx, &ids, `SELECT id FROM deployments WHERE pushed_commit IS NOT NULL
		AND (status = 'active' AND update_state IN ('none', 'failed') OR status = 'failed') ORDER BY id LIMIT 100`)
}

// SaveCommit records which version runs, and the current name of its repository.
func (s *Store) SaveCommit(ctx context.Context, d domain.Deployment) error {
	_, err := s.exec(ctx, `UPDATE deployments SET repo_or_image = ?, git_commit = ?, git_commit_message = ?,
		pushed_commit = IF(pushed_commit = ?, NULL, pushed_commit) WHERE id = ? AND github_repo_id = ?`,
		d.RepoOrImage, d.GitCommit, d.GitCommitMessage, d.GitCommit, d.ID, d.GitHubRepoID)
	return err
}

// SetAutoDeploy also drops a waiting push when it is switched off.
func (s *Store) SetAutoDeploy(ctx context.Context, id int64, enabled bool) error {
	_, err := s.exec(ctx, `UPDATE deployments SET auto_deploy = ?, pushed_commit = IF(?, pushed_commit, NULL), updated_at = ? WHERE id = ?`,
		enabled, enabled, Now(), id)
	return err
}
