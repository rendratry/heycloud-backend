-- Hey Cloud's own registration as a GitHub App. There is at most one row.
CREATE TABLE github_app (
  id                TINYINT UNSIGNED NOT NULL PRIMARY KEY,
  app_id            BIGINT UNSIGNED NOT NULL,
  slug              VARCHAR(100) NOT NULL,
  name              VARCHAR(100) NOT NULL,
  owner             VARCHAR(100) NOT NULL,
  client_id         VARCHAR(100) NOT NULL,
  -- JSON with the client secret, the webhook secret and the private key.
  encrypted_secrets TEXT NOT NULL,
  created_at        BIGINT NOT NULL,
  -- When GitHub last reported something with a valid signature.
  last_event_at     BIGINT NULL
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

-- The GitHub account of a client. Two clients may share one.
CREATE TABLE github_accounts (
  user_id          BIGINT UNSIGNED NOT NULL PRIMARY KEY,
  github_id        BIGINT UNSIGNED NOT NULL,
  login            VARCHAR(100) NOT NULL,
  -- JSON with the access and refresh token of the client.
  encrypted_tokens TEXT NOT NULL,
  created_at       BIGINT NOT NULL,
  KEY idx_github_accounts_github (github_id),
  CONSTRAINT fk_github_accounts_user FOREIGN KEY (user_id) REFERENCES users (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

ALTER TABLE deployments
  -- Set when the repository comes from the client's GitHub account, instead of
  -- a public address. The ID survives a new name of the repository.
  ADD COLUMN github_repo_id BIGINT UNSIGNED NULL,
  ADD COLUMN git_branch VARCHAR(255) NOT NULL DEFAULT '',
  ADD COLUMN auto_deploy BOOLEAN NOT NULL DEFAULT TRUE,
  -- A push that no deployment has started for yet.
  ADD COLUMN pushed_commit VARCHAR(64) NULL,
  -- The version that runs.
  ADD COLUMN git_commit VARCHAR(64) NULL,
  ADD COLUMN git_commit_message VARCHAR(200) NOT NULL DEFAULT '',
  ADD KEY idx_deployments_github_repo (github_repo_id),
  ADD KEY idx_deployments_pushed (pushed_commit);
