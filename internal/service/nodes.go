package service

import (
	"context"
	"errors"
	"net/netip"
	"regexp"
	"slices"
	"sync"
	"time"

	"github.com/rendratry/heycloud-backend/internal/crypto"
	"github.com/rendratry/heycloud-backend/internal/domain"
	"github.com/rendratry/heycloud-backend/internal/orchestrator"
	"github.com/rendratry/heycloud-backend/internal/repository"
)

// Nodes manages the VPS registry.
type Nodes struct {
	Store    *repository.Store
	Cipher   *crypto.Cipher
	Executor orchestrator.NodeExecutor
	// ValidateKeys rejects unusable SSH keys. It is off in mock mode.
	ValidateKeys bool
	Monitor      orchestrator.Monitor

	setups  chan int64
	running sync.Map // node id -> *setupRun
	wg      sync.WaitGroup
}

type NodeInput struct {
	Name           string   `json:"name" validate:"required,max=120"`
	Provider       string   `json:"provider" validate:"required,max=60"`
	Region         string   `json:"region" validate:"required,max=60"`
	IPAddress      string   `json:"ip_address" validate:"required,ip"`
	SSHPort        int      `json:"ssh_port" validate:"required,gte=1,lte=65535"`
	SSHUser        string   `json:"ssh_user" validate:"required,max=64"`
	AuthType       string   `json:"auth_type" validate:"required,oneof=ssh_key password"`
	SSHCredential  string   `json:"ssh_credential" validate:"max=16384"`
	MaxDeployments int      `json:"max_deployments" validate:"required,gte=1,lte=10000"`
	Status         string   `json:"status" validate:"omitempty,oneof=active maintenance offline"`
	Tags           []string `json:"tags" validate:"max=20,dive,required,max=60"`
	// ResetHostKey accepts a new server identity, for example after a reinstall.
	ResetHostKey bool `json:"reset_host_key"`
}

var tagPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

func (s *Nodes) apply(n *domain.Node, in NodeInput) error {
	addr, err := netip.ParseAddr(in.IPAddress)
	if err != nil {
		return domain.E(domain.KindInvalid, "invalid_ip", "ip_address is not a valid IP address")
	}
	for _, t := range in.Tags {
		if !tagPattern.MatchString(t) {
			return domain.E(domain.KindInvalid, "invalid_tag", "tag %q may only use a-z, 0-9 and hyphens", t)
		}
	}
	if in.SSHCredential != "" {
		if s.ValidateKeys {
			if err := orchestrator.ValidateCredential(in.AuthType, in.SSHCredential); err != nil {
				return domain.E(domain.KindInvalid, "invalid_credential", "%s", err)
			}
		}
		if n.EncryptedCredential, err = s.Cipher.Encrypt(in.SSHCredential); err != nil {
			return err
		}
	} else if n.EncryptedCredential == "" || n.AuthType != in.AuthType {
		return domain.E(domain.KindInvalid, "credential_required", "ssh_credential is required for a new node or auth type")
	}
	ip := addr.String()
	if in.ResetHostKey || n.IPAddress != ip || n.SSHPort != in.SSHPort {
		n.SSHHostKey = nil
	}
	if in.Status == "" {
		in.Status = domain.NodeActive
	}
	n.Name, n.Provider, n.Region, n.IPAddress, n.SSHPort = in.Name, in.Provider, in.Region, ip, in.SSHPort
	n.SSHUser, n.AuthType, n.MaxDeployments, n.Status = in.SSHUser, in.AuthType, in.MaxDeployments, in.Status
	slices.Sort(in.Tags)
	n.Tags = slices.Compact(in.Tags)
	return nil
}

func nodeSaveError(err error) error {
	if repository.IsDuplicate(err) {
		return domain.E(domain.KindConflict, "node_exists", "a node with this IP address and SSH port already exists")
	}
	return err
}

func (s *Nodes) Create(ctx context.Context, in NodeInput) (domain.Node, error) {
	var n domain.Node
	if err := s.apply(&n, in); err != nil {
		return n, err
	}
	n.SetupStatus = domain.SetupQueued
	if err := s.Store.CreateNode(ctx, &n); err != nil {
		return n, nodeSaveError(err)
	}
	s.wakeSetup(n.ID)
	return s.Get(ctx, n.ID)
}

func (s *Nodes) Get(ctx context.Context, id int64) (domain.Node, error) {
	n, err := s.Store.NodeByID(ctx, id)
	return n, orNotFound(err, "node")
}

func (s *Nodes) Update(ctx context.Context, id int64, in NodeInput) (domain.Node, error) {
	n, err := s.Get(ctx, id)
	if err != nil {
		return n, err
	}
	old := n
	if err := s.apply(&n, in); err != nil {
		return n, err
	}
	if err := s.Store.UpdateNode(ctx, &n); err != nil {
		return n, nodeSaveError(err)
	}
	// Without a pinned key the next connection may reach another server.
	moved := old.SSHHostKey != nil && n.SSHHostKey == nil || old.IPAddress != n.IPAddress || old.SSHPort != n.SSHPort
	// Corrected details are usually the answer to a failed setup.
	if moved || old.SetupStatus == domain.SetupFailed {
		if err := s.queueSetup(ctx, id, moved); err != nil {
			return n, err
		}
	}
	return s.Get(ctx, id)
}

func (s *Nodes) Delete(ctx context.Context, id int64) error {
	// A service that moved away may still be reached through this node.
	if moving, err := s.Store.NodeHasMoves(ctx, id); err != nil {
		return err
	} else if moving {
		return domain.E(domain.KindConflict, "node_in_use", "finish every move from or to this node before deleting it")
	}
	found, err := s.Store.DeleteNode(ctx, id)
	if repository.IsReferenced(err) {
		return domain.E(domain.KindConflict, "node_in_use", "move every deployment off this node before deleting it")
	}
	if err == nil && !found {
		return domain.NotFound("node")
	}
	return err
}

type TestResult struct {
	OK        bool                    `json:"ok"`
	Error     string                  `json:"error,omitempty"`
	LatencyMS int64                   `json:"latency_ms"`
	Specs     *orchestrator.NodeSpecs `json:"specs"`
}

// Test connects to the node and stores its specs. An unreachable node is a
// normal result, not an API error.
func (s *Nodes) Test(ctx context.Context, id int64) (TestResult, error) {
	n, err := s.Get(ctx, id)
	if err != nil {
		return TestResult{}, err
	}
	target, err := s.Target(ctx, n)
	if err != nil {
		return TestResult{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	start := time.Now()
	specs, err := s.Executor.Probe(ctx, target)
	result := TestResult{LatencyMS: time.Since(start).Milliseconds()}
	if err != nil {
		result.Error = err.Error()
		// The request may have timed out, so record the check separately.
		return result, s.Store.TouchNode(context.WithoutCancel(ctx), id)
	}
	result.OK, result.Specs = true, &specs
	return result, s.Store.SaveNodeSpecs(ctx, id, specs.CPUCores, specs.RAMTotalMB, specs.DiskTotalGB)
}

// Target decrypts the credential for one executor call.
func (s *Nodes) Target(ctx context.Context, n domain.Node) (orchestrator.Target, error) {
	credential, err := s.Cipher.Decrypt(n.EncryptedCredential)
	if err != nil {
		return orchestrator.Target{}, errors.New("the stored credential cannot be decrypted; check ENCRYPTION_MASTER_KEY or save the credential again")
	}
	t := orchestrator.Target{NodeID: n.ID, IP: n.IPAddress, Port: n.SSHPort, User: n.SSHUser, AuthType: n.AuthType, Credential: credential,
		PinHostKey: func(key string) error { return s.Store.PinHostKey(ctx, n.ID, key) }}
	if n.SSHHostKey != nil {
		t.HostKey = *n.SSHHostKey
	}
	return t, nil
}
