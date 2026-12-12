package needletail

import (
	"slices"
	"strings"
	"testing"

	"github.com/camfinc/stormo/internal/needletail/wire"
	"github.com/camfinc/stormo/pkg/engine"
	"github.com/camfinc/stormo/pkg/instance"
	"github.com/camfinc/stormo/pkg/manifest"
	"go.yaml.in/yaml/v3"
)

// A granted capability made from the browser template answers web content: the compile renders it
// in needletail.yaml web.capabilities (so the entry screen judges its answers); a capability from
// another template, or a browser one the agent is not granted, is not listed; with none, no web:
// block is rendered for it.
func TestWebCapabilitiesRender(t *testing.T) {
	render := func(inst *instance.Instance, a *manifest.Agent) (*wire.WebConfig, string) {
		t.Helper()
		files, err := New(inst).Compile(a, engine.CompileContext{Instance: inst, Target: manifest.AWS})
		if err != nil {
			t.Fatal(err)
		}
		raw := files["needletail.yaml"]
		var c struct {
			Web *wire.WebConfig `yaml:"web"`
		}
		if err := yaml.Unmarshal(raw, &c); err != nil {
			t.Fatal(err)
		}
		return c.Web, string(raw)
	}

	inst, a := atlas(t)
	if web, raw := render(inst, a); web != nil || strings.Contains(raw, "web:") {
		t.Fatalf("no browser capability, yet web = %+v:\n%s", web, raw)
	}

	inst.Capabilities = append(inst.Capabilities,
		instance.Capability{Name: "page.browse", Kind: "service", Template: "browser"},
		instance.Capability{Name: "page.other", Kind: "service", Template: "browser"},
		instance.Capability{Name: "doc.render", Kind: "container", Template: "pdf"})
	granted := *a
	granted.Capabilities = append(slices.Clone(a.Capabilities), "page.browse", "doc.render")
	web, raw := render(inst, &granted)
	if web == nil || !slices.Equal(web.Capabilities, []string{"page.browse"}) {
		t.Fatalf("web = %+v:\n%s", web, raw)
	}
	if web, raw := render(inst, a); web != nil && len(web.Capabilities) > 0 {
		t.Errorf("an ungranted browser capability was rendered: %+v:\n%s", web, raw)
	}
}
