package domain

import (
	"database/sql/driver"
	"encoding/json"
	"regexp"
	"slices"
	"time"
)

// What a mining signal is based on.
const (
	MiningProcess = "process" // a process has the name of a miner
	MiningCommand = "command" // a process was started with mining options
	MiningSetting = "setting" // an environment variable points to a pool
	MiningProgram = "program" // a running program contains mining code
	MiningPool    = "pool"    // it tried to reach a known pool
	MiningPort    = "port"    // it tried a port that pools use
	MiningCPU     = "cpu"     // it uses its whole CPU for hours, without visitors to explain it
)

const (
	MiningSuspected = "suspected"
	MiningCertain   = "certain"

	MiningOpen      = "open"
	MiningSuspended = "suspended"
	MiningSafe      = "safe"

	// MiningSafeFor is how long the same signals are ignored after staff called
	// them safe.
	MiningSafeFor = 30 * 24 * time.Hour
	// Clients choose the names of processes, so the list must have an end.
	maxMiningSignals = 20
)

type MiningSignal struct {
	Kind   string `json:"kind"`
	Detail string `json:"detail"`
	// Count is the refused connections of a pool or port, and the percentage of
	// a cpu signal.
	Count int `json:"count"`
}

func (s MiningSignal) certain() bool { return s.Kind != MiningPort && s.Kind != MiningCPU }

// MiningSignals maps a JSON array column.
type MiningSignals []MiningSignal

func (l MiningSignals) Level() string {
	if slices.ContainsFunc(l, MiningSignal.certain) {
		return MiningCertain
	}
	return MiningSuspected
}

func (l MiningSignals) find(s MiningSignal) int {
	return slices.IndexFunc(l, func(o MiningSignal) bool { return o.Kind == s.Kind && o.Detail == s.Detail })
}

// Merge adds new signals and updates the counts of known ones.
func (l MiningSignals) Merge(more MiningSignals) MiningSignals {
	out := slices.Clone(l)
	for _, s := range more {
		if i := out.find(s); i >= 0 {
			out[i].Count = s.Count
		} else if len(out) < maxMiningSignals {
			out = append(out, s)
		}
	}
	return out
}

// Except leaves out the signals that are in known.
func (l MiningSignals) Except(known MiningSignals) MiningSignals {
	return slices.DeleteFunc(slices.Clone(l), func(s MiningSignal) bool { return known.find(s) >= 0 })
}

func (l MiningSignals) Value() (driver.Value, error) {
	b, err := json.Marshal([]MiningSignal(l))
	return string(b), err
}

func (l *MiningSignals) Scan(src any) error { return scanJSON(src, l) }

// MiningCase is a service that staff has to decide on, or has decided on.
type MiningCase struct {
	ID           int64         `db:"id" json:"id"`
	DeploymentID int64         `db:"deployment_id" json:"deployment_id"`
	Level        string        `db:"level" json:"level"`
	Signals      MiningSignals `db:"signals" json:"signals"`
	Status       string        `db:"status" json:"status"`
	DetectedAt   int64         `db:"detected_at" json:"detected_at"`
	LastSeenAt   int64         `db:"last_seen_at" json:"last_seen_at"`
	ResolvedAt   *int64        `db:"resolved_at" json:"resolved_at"`
	ResolvedBy   *int64        `db:"resolved_by" json:"-"`
	OpenID       *int64        `db:"open_deployment_id" json:"-"`
}

var (
	minerNames  = regexp.MustCompile(`(?i)xmrig|xmr-?stak|cpuminer|ccminer|cgminer|ethminer|nbminer|lolminer|srbminer|nanominer|minergate|coinhive|cryptonight|(?:monero|crypto|xmr)[-_]?miner`)
	poolAddress = regexp.MustCompile(`(?i)stratum[12]?(?:\+[a-z]+)?://`)
)

// NamesMiner recognizes the image or repository of a well-known miner.
func NamesMiner(source string) bool { return minerNames.MatchString(source) }

// NamesPool recognizes the address of a mining pool in a setting.
func NamesPool(value string) bool { return poolAddress.MatchString(value) }
