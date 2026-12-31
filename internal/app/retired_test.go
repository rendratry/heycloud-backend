package app

import (
	"bytes"
	_ "embed"
	"testing"

	"github.com/rendratry/heycloud-backend/internal/config"
	"github.com/rendratry/heycloud-backend/internal/crypto"
	"github.com/rendratry/heycloud-backend/internal/service"
)

//go:embed testdata/retired-cafe.html
var retiredCafe string

// Existing installations get the new café design, unless staff edited theirs.
func TestRetiredCafeIsReplaced(t *testing.T) {
	e := newEnv(t)
	ctx := t.Context()
	cipher, _ := crypto.New(bytes.Repeat([]byte{1}, 32))
	cafe, err := e.store.SiteTemplateByID(ctx, 3)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		html     string
		replaced bool
	}{{retiredCafe, true}, {retiredCafe + "<!-- ours -->", false}} {
		old := cafe
		old.HTML, old.Name, old.SampleName, old.IsActive = c.html, "Kafe kami", "Warung Kopi Pojok", false
		if err := e.store.UpdateSiteTemplate(ctx, &old); err != nil {
			t.Fatal(err)
		}
		if err := service.Seed(ctx, &config.Config{OrchestratorMode: "mock"}, e.store, cipher); err != nil {
			t.Fatal(err)
		}
		got, err := e.store.SiteTemplateByID(ctx, 3)
		if err != nil || (got.HTML == cafe.HTML) != c.replaced || (got.SampleName == cafe.SampleName) != c.replaced || got.Name != "Kafe kami" || got.IsActive {
			t.Fatalf("replaced must be %v and other settings must stay: %v %+v", c.replaced, err, got.Name)
		}
	}
}
