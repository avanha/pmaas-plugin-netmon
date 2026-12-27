package http

import (
	"strings"
	"testing"
	"text/template"

	"github.com/avanha/pmaas-plugin-netmon/data"
)

func TestHostInterfaceWithRenderer_RateHistory_succeeds(t *testing.T) {

}

func TestRenderRateGraph_DrawsGapsForUnknownSlotsAndNeverDividesByZero(t *testing.T) {
	out := []uint64{0, 800, 0, 400}
	in := []uint64{0, 1600, 0, 0}

	html, err := RenderRateGraph([]bool{false, true, true, true}, out, in)

	if err != nil {
		t.Fatal(err)
	}

	if strings.Count(html, "bar-container gap") != 1 || !strings.Contains(html, "No data") {
		t.Errorf("the unknown slot must be drawn as a gap: %s", html)
	}

	if !strings.Contains(html, "height: 100%") || !strings.Contains(html, "height: 25%") {
		t.Errorf("bars should scale to the largest known rate: %s", html)
	}

	// Nothing known at all, or all rates zero, must not produce NaN heights.
	for _, known := range [][]bool{{false, false, false, false}, {true, true, true, true}} {
		html, err = RenderRateGraph(known, make([]uint64, 4), make([]uint64, 4))

		if err != nil || strings.Contains(html, "NaN") || strings.Contains(html, "-9223372036854775808") {
			t.Errorf("unexpected output for %v: %v %s", known, err, html)
		}
	}

	if _, err = RenderRateGraph([]bool{true}, out, in); err == nil {
		t.Error("mismatched series lengths must be rejected")
	}
}

func TestNetInterfaceTemplate_ShowsADashForAnUnknownCurrentRate(t *testing.T) {
	tmpl, err := template.New("net_interface.htmlt").Funcs(netInterfaceTemplate.FuncMap).
		ParseFS(contentFS, "content/templates/net_interface.htmlt")

	if err != nil {
		t.Fatalf("the template does not parse: %v", err)
	}

	render := func(d data.NetInterfaceData) string {
		var out strings.Builder

		if err := tmpl.ExecuteTemplate(&out, "net_interface.htmlt", &d); err != nil {
			t.Fatalf("the template does not execute: %v", err)
		}

		return out.String()
	}

	var unknown data.NetInterfaceData
	html := render(unknown)

	if !strings.Contains(html, "&ndash;") || !strings.Contains(html, "bar-container gap") {
		t.Errorf("an interface with no rate should show a dash and a gap graph")
	}

	known := data.NetInterfaceData{CurrentHistoryIndex: 3}
	known.BytesOutRateHistory[3] = 125000
	known.BytesInRateHistory[3] = 250000
	known.SetRateKnown(3, true)
	html = render(known)

	if !strings.Contains(html, "1.0 Mbps") || !strings.Contains(html, "2.0 Mbps") {
		t.Errorf("a known rate must be shown: %s", html)
	}
}
