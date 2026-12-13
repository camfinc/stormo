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

// A granted capability made from the browser template answers web content: for an agent with the
// entry filter the compile renders it in needletail.yaml web.capabilities (so the entry screen
// judges its answers); a capability from another template, a browser one the agent is not
// granted, or any agent without the filter (no screen; possibly an older image) gets none.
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
	// atlas has no entry filter: nothing is listed, whatever it is granted
	if web, raw := render(inst, &granted); web != nil && len(web.Capabilities) > 0 {
		t.Fatalf("an agent without the entry filter got web.capabilities: %+v:\n%s", web, raw)
	}
	filter := &agentConfig{Approvals: &wire.ApprovalsConfig{Endorse: &wire.EndorseConfig{Screen: "decision.ask", Filter: true}}}
	if w := withWebCapabilities(nil, &granted, inst, filter); w == nil || !slices.Equal(w.Capabilities, []string{"page.browse"}) {
		t.Fatalf("with the entry filter: %+v", w)
	}
	if w := withWebCapabilities(&wire.WebConfig{TrustedHosts: []string{"docs.example.com"}}, &granted, inst, filter); w == nil || len(w.TrustedHosts) != 1 || len(w.Capabilities) != 1 {
		t.Errorf("the rest of web: is kept: %+v", w)
	}
	if w := withWebCapabilities(nil, a, inst, filter); w != nil {
		t.Errorf("an ungranted browser capability was listed: %+v", w)
	}
}
