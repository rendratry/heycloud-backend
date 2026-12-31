package orchestrator

import (
	"net/netip"
	"slices"
	"testing"

	"github.com/rendratry/heycloud-backend/internal/domain"
)

func TestParseGuard(t *testing.T) {
	sites := []SiteRef{{ID: 1}, {ID: 2}, {ID: 3}}
	pools := map[netip.Addr]string{netip.MustParseAddr("9.9.9.9"): "pool.example", netip.MustParseAddr("9.9.9.8"): "pool.example"}
	found, complete := parseGuard([]string{
		"some warning",
		"net\t10.64.0.18\tpool\t9.9.9.9\t3",
		"net\t10.64.0.18\tpool\t9.9.9.8\t4",
		"net\t10.64.0.34\tport\t3333\t4",
		"net\t10.64.9.34\tport\t3333\t400",
		"hit\thc-site-3\tprocess\txmrig",
		"hit\thc-site-3-next\tprocess\txmrig",
		"hit\thc-site-2-next\tprocess\tminerd",
		"hit\thc-site-99\tprocess\txmrig",
		"done",
	}, sites, pools)
	if !complete || len(found) != 3 {
		t.Fatalf("complete %v, found %v", complete, found)
	}
	if !slices.Equal(found[1], domain.MiningSignals{{Kind: "pool", Detail: "pool.example", Count: 7}}) || found[1].Level() != domain.MiningCertain {
		t.Fatalf("unexpected pool signals %v", found[1])
	}
	if !slices.Equal(found[3], domain.MiningSignals{{Kind: "process", Detail: "xmrig"}}) {
		t.Fatalf("unexpected process signals %v", found[3])
	}
	if !slices.Equal(found[2], domain.MiningSignals{{Kind: "process", Detail: "minerd"}}) {
		t.Fatalf("a miner in a new version was not found: %v", found[2])
	}
	if _, complete := parseGuard([]string{"hit\thc-site-3\tprocess\txmrig"}, sites, pools); complete {
		t.Fatal("a scan without its last line is not complete")
	}
}

func TestBusyWithoutVisitors(t *testing.T) {
	for _, c := range []struct {
		name                   string
		cores, limit, requests float64
		want                   bool
	}{
		{"idle", 0.05, 1, 0, false},
		{"miner", 0.99, 1, 0, true},
		{"miner that is also visited a little", 0.95, 1, 300, true},
		{"busy shop", 0.9, 1, 40_000, false},
		{"started an hour ago", 0.17, 1, 0, false},
		{"not measured", 0, 0, 0, false},
	} {
		if _, got := busyWithoutVisitors(c.cores, c.limit, c.requests); got != c.want {
			t.Errorf("%s: got %v", c.name, got)
		}
	}
}
