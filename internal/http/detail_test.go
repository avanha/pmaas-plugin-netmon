package http

import (
	"encoding/json"
	"html"
	"io/fs"
	"strings"
	"testing"
	"text/template"

	"github.com/avanha/pmaas-plugin-netmon/data"
	"github.com/avanha/pmaas-plugin-netmon/entities"
	"github.com/avanha/pmaas-spi"
)

// engineContainer parses a template from the plugin's content, as the template engine plugin does.
type engineContainer struct {
	spi.IPMAASContainer
}

func (c *engineContainer) GetTemplate(info *spi.TemplateInfo) (spi.CompiledTemplate, error) {
	content, err := fs.Sub(contentFS, "content")

	if err != nil {
		return spi.CompiledTemplate{}, err
	}

	root, err := template.New("unused_root").Funcs(info.FuncMap).ParseFS(content, info.Paths...)

	if err != nil {
		return spi.CompiledTemplate{}, err
	}

	return spi.CompiledTemplate{Instance: root.Templates()[0], Styles: info.Styles, Scripts: info.Scripts}, nil
}

const hostId = "github.com/avanha/pmaas-plugin-netmon_plugin_Host_1"

func hostState() data.HostData {
	return data.HostData{
		Name: "router", PmaasEntityId: hostId,
		NetInterfaceDataList: []data.NetInterfaceData{
			{PmaasEntityId: "if-b", Name: "wan"}, {PmaasEntityId: "if-a", Name: "lan"},
		},
	}
}

func TestNewHostWithInterfaces_HasThePathOfItsPageAndItsInterfacesInOrderOfName(t *testing.T) {
	render := func(any) (string, error) { return "card", nil }
	host := newHostWithInterfaces(hostState(), render)

	if host.PagePath != spi.EntityPath(hostId) {
		t.Errorf("page path %q", host.PagePath)
	}

	if len(host.Interfaces) != 2 || host.Interfaces[0].NetInterface.Name != "lan" || host.Interfaces[1].NetInterface.Name != "wan" {
		t.Errorf("interfaces in order of name: %+v", host.Interfaces)
	}

	if host.Interfaces[0].NetInterface.PmaasEntityId != "if-a" {
		t.Error("an interface keeps its entity id")
	}

	// A host with no entity id has no page to link to.
	state := hostState()
	state.PmaasEntityId = ""

	if newHostWithInterfaces(state, render).PagePath != "" {
		t.Error("no id, no page")
	}
}

func TestHostView_IsAHostWithInterfacesWhichIsWhatTheDetailRendererIsFoundBy(t *testing.T) {
	handler := &Handler{container: &engineContainer{}}

	value, err := handler.HostView(hostState())

	if err != nil {
		t.Fatal(err)
	}

	if _, ok := value.(*hostWithInterfaces); !ok {
		t.Errorf("the value of a host's view is a %T", value)
	}
}

func mustRenderDetail(t *testing.T, state data.HostData) string {
	t.Helper()

	handler := &Handler{container: &engineContainer{}}
	renderer, err := handler.hostDetailRendererFactory()

	if err != nil {
		t.Fatal(err)
	}

	value, err := handler.HostView(state)

	if err != nil {
		t.Fatal(err)
	}

	var page strings.Builder

	if err := renderer.StreamingRenderFunc(&page, spi.EntityDetail{EntityId: hostId, Name: state.Name, Value: value}); err != nil {
		t.Fatal(err)
	}

	return page.String()
}

func TestHostDetailRenderer_HasTheNumbersTheChartTheStripAndTheInterfaces(t *testing.T) {
	page := mustRenderDetail(t, hostState())

	for _, want := range []string{
		`class="netmon-detail"`,
		`class="pmaas-stats detail-now" data-url="` + html.EscapeString(spi.EntityDataPath(hostId, entities.CurrentSource)) + `" data-refresh="30"`,
		`data-stat="reachability" data-format="reachability"`, `data-stat="uptime_seconds" data-format="uptime"`,
		`data-stat="rtt_average" data-format="milliseconds"`, `data-stat="packet_loss"`,
		`class="pmaas-chart-controls"`,
		`class="pmaas-chart" data-url="` + html.EscapeString(spi.EntityDataPath(hostId, entities.PingSource)) + `"`,
		`class="pmaas-strip detail-strip" data-url="` + html.EscapeString(spi.EntityDataPath(hostId, entities.StateSource)) + `" data-states="up,down" data-names="Up,Down"`,
		`class="strip-key up"`, `class="strip-key down"`, `class="strip-key nodata"`,
		`>Interfaces</h3>`, `class="detail-interface"`,
		`class="pmaas-chart" data-url="` + html.EscapeString(spi.EntityDataPath("if-a", entities.TrafficSource)) + `" data-default-range="24h"`,
		`class="pmaas-table detail-daily" data-url="` + html.EscapeString(spi.EntityDataPath("if-b", entities.InterfaceDailySource)) + `"`,
		`&#34;name&#34;:&#34;rate_in&#34;`, `&#34;format&#34;:&#34;bytes&#34;`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %q:\n%s", want, page)
		}
	}

	if strings.Count(page, `class="detail-interface"`) != 2 {
		t.Errorf("a block for each interface:\n%s", page)
	}

	// A host with no interfaces has no interfaces section.
	state := hostState()
	state.NetInterfaceDataList = nil

	if strings.Contains(mustRenderDetail(t, state), "Interfaces") {
		t.Error("no interfaces, no section")
	}
}

func TestPingSeries_IsValidJSONOfColumnsThePingSourceHas(t *testing.T) {
	var series []struct {
		Name string `json:"name"`
		Axis string `json:"axis"`
	}

	if err := json.Unmarshal([]byte(pingSeries), &series); err != nil {
		t.Fatalf("the series are not JSON: %v", err)
	}

	names := map[string]string{}

	for _, s := range series {
		names[s.Name] = s.Axis
	}

	if names["rtt_average"] != "left" || names["rtt_min"] != "left" || names["rtt_max"] != "left" || names["packet_loss"] != "right" || len(names) != 4 {
		t.Errorf("%v", names)
	}
}

func TestHostDetailRenderer_RejectsAnEntityThatIsNotAHostDetail(t *testing.T) {
	handler := &Handler{container: &engineContainer{}}
	renderer, err := handler.hostDetailRendererFactory()

	if err != nil {
		t.Fatal(err)
	}

	var out strings.Builder

	if err := renderer.StreamingRenderFunc(&out, "not a detail"); err == nil {
		t.Error("not an EntityDetail")
	}

	if err := renderer.StreamingRenderFunc(&out, spi.EntityDetail{Value: 3}); err == nil {
		t.Error("the value is not a host")
	}
}

func TestDetailInterfaces_HaveThePathsOfTheirChartsAndAnInterfaceWithNoIdHasNone(t *testing.T) {
	interfaces := []*hostInterfaceWithRenderer{
		{NetInterface: data.NetInterfaceData{PmaasEntityId: "if-a"}}, {NetInterface: data.NetInterfaceData{}},
	}

	got := detailInterfaces(interfaces)

	if got[0].TrafficPath != spi.EntityDataPath("if-a", entities.TrafficSource) || got[0].DailyPath != spi.EntityDataPath("if-a", entities.InterfaceDailySource) {
		t.Errorf("%+v", got[0])
	}

	if got[1].TrafficPath != "" || got[1].DailyPath != "" || got[1].Interface != interfaces[1] {
		t.Errorf("no id, no charts: %+v", got[1])
	}
}

func TestInterfaceChartDefinitions_AreValidJSONOfTheColumnsTheirSourcesHave(t *testing.T) {
	var series []struct {
		Name  string `json:"name"`
		Scale string `json:"scale"`
	}

	if err := json.Unmarshal([]byte(trafficSeries), &series); err != nil || len(series) != 2 || series[0].Name != "rate_in" ||
		series[1].Name != "rate_out" || series[0].Scale != series[1].Scale {
		t.Errorf("the traffic series: %v %+v", err, series)
	}

	var columns []struct {
		Name   string `json:"name"`
		Format string `json:"format"`
	}

	if err := json.Unmarshal([]byte(interfaceDailyColumns), &columns); err != nil || len(columns) != 3 ||
		columns[0].Name != "time" || columns[1].Name != "bytes_in" || columns[2].Format != "bytes" {
		t.Errorf("the daily columns: %v %+v", err, columns)
	}
}
