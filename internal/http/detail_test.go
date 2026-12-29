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
			{PmaasEntityId: "if-b", Name: "wan", PhysAddress: "aa:bb", Speed: 100_000_000}, {PmaasEntityId: "if-a", Name: "lan"},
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
		`class="pmaas-chart" data-url="` + html.EscapeString(spi.EntityDataPath("if-b", entities.InterfaceDailySource)) + `" data-default-range="24h" data-fit-axes="true" data-day-bars="true"`,
		`&#34;name&#34;:&#34;rate_in&#34;`, `&#34;style&#34;:&#34;bars&#34;`, `&#34;convert&#34;:&#34;bytes&#34;`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %q:\n%s", want, page)
		}
	}

	// The interfaces are drawn by the page, in order of name, with their counters and no rate graph of the list's card.
	for _, want := range []string{
		`<span class="detail-interface-name">lan</span>`, `<span class="detail-interface-name">wan</span>`, `aa:bb`,
		`<th>Now</th>`, `<th>Month to date</th>`, `<span class="stat-label">Speed</span><span class="stat-value">100.0 Mbps</span>`,
		`<span class="stat-label">Speed</span><span class="stat-value">Unknown</span>`,
		`class="pmaas-stats detail-interface-period" data-url="` + html.EscapeString(spi.EntityDataPath("if-a", entities.InterfaceTotalsSource)) + `"`,
		`<th>Selected period</th>`, `data-stat="bytes_out" data-format="bytes"`, `data-stat="errors_in" data-format="count"`,
		`data-stat="discards_out" data-format="count"`,
		`class="pmaas-markers detail-markers" data-url="` + html.EscapeString(spi.EntityDataPath("if-a", entities.IpChangesSource)) + `" data-marker-name="IP changed">`,
		`data-fit-axes="true"`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %q:\n%s", want, page)
		}
	}

	for _, unwanted := range []string{"bar-graph", "graph-container", "entity-netmon-host-net-interface", "<th>Total</th>", "<th>Packets</th>"} {
		if strings.Contains(page, unwanted) {
			t.Errorf("the page has the list's card (%q)", unwanted)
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

func TestPingSeries_IsValidJSONOfColumnsThePingSourceHasAndTheRoundTripTimesShareOneAxis(t *testing.T) {
	var series []struct {
		Name  string `json:"name"`
		Axis  string `json:"axis"`
		Scale string `json:"scale"`
	}

	if err := json.Unmarshal([]byte(pingSeries), &series); err != nil {
		t.Fatalf("the series are not JSON: %v", err)
	}

	byName := map[string]int{}

	for i, s := range series {
		byName[s.Name] = i
	}

	if len(series) != 4 {
		t.Fatalf("%+v", series)
	}

	average, lowest, highest, loss := series[byName["rtt_average"]], series[byName["rtt_min"]], series[byName["rtt_max"]], series[byName["packet_loss"]]

	if average.Axis != "left" || lowest.Axis != "left" || highest.Axis != "left" || loss.Axis != "right" {
		t.Errorf("axes: %+v", series)
	}

	// A series with no scale of its own is on a scale named for itself, which is an axis of its own: one scale, one axis.
	if average.Scale == "" || average.Scale != lowest.Scale || average.Scale != highest.Scale {
		t.Errorf("the round trip times must share a scale: %+v", series)
	}

	if loss.Scale != "" {
		t.Errorf("loss has a scale of its own, which is the right axis: %+v", loss)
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

func TestFormatSpeed_IsTheSpeedOfALinkAndSaysSoWhenItIsOnlyALimitOrNotKnown(t *testing.T) {
	for in, want := range map[uint64]string{
		0: "Unknown", 10_000_000: "10.0 Mbps", 100_000_000: "100.0 Mbps", 1_000_000_000: "1.0 Gbps", 4294967295: "At least 4.3 Gbps", 10_000_000_000: "At least 4.3 Gbps",
	} {
		if got := FormatSpeed(in); got != want {
			t.Errorf("%d: got %q, want %q", in, got, want)
		}
	}
}

func TestDetailInterfaces_HaveThePathsOfTheirChartsAndAnInterfaceWithNoIdHasNone(t *testing.T) {
	interfaces := []*hostInterfaceWithRenderer{
		{NetInterface: data.NetInterfaceData{PmaasEntityId: "if-a"}}, {NetInterface: data.NetInterfaceData{}},
	}

	got := detailInterfaces(interfaces)

	if got[0].TrafficPath != spi.EntityDataPath("if-a", entities.TrafficSource) || got[0].DailyPath != spi.EntityDataPath("if-a", entities.InterfaceDailySource) ||
		got[0].IpChangesPath != spi.EntityDataPath("if-a", entities.IpChangesSource) || got[0].TotalsPath != spi.EntityDataPath("if-a", entities.InterfaceTotalsSource) {
		t.Errorf("%+v", got[0])
	}

	if got[1].TrafficPath != "" || got[1].DailyPath != "" || got[1].IpChangesPath != "" || got[1].TotalsPath != "" || got[1].Interface != interfaces[1] {
		t.Errorf("no id, no charts: %+v", got[1])
	}
}

func TestInterfaceChartDefinitions_AreValidJSONOfTheColumnsTheirSourcesHave(t *testing.T) {
	var series []struct {
		Name    string `json:"name"`
		Scale   string `json:"scale"`
		Convert string `json:"convert"`
	}

	// The rates are in bits per second, which the chart shows in the unit that suits them.
	if err := json.Unmarshal([]byte(trafficSeries), &series); err != nil || len(series) != 2 || series[0].Name != "rate_out" ||
		series[1].Name != "rate_in" || series[0].Scale != series[1].Scale || series[0].Convert != "bits" || series[1].Convert != "bits" {
		t.Errorf("the traffic series: %v %+v", err, series)
	}

	var days []struct {
		Name    string `json:"name"`
		Scale   string `json:"scale"`
		Style   string `json:"style"`
		Side    string `json:"side"`
		Convert string `json:"convert"`
	}

	// Bytes sent and received, as bars side by side, on one scale in the unit that suits them.
	if err := json.Unmarshal([]byte(dailySeries), &days); err != nil || len(days) != 2 || days[0].Name != "bytes_out" || days[1].Name != "bytes_in" ||
		days[0].Scale != days[1].Scale || days[0].Style != "bars" || days[1].Style != "bars" || days[0].Side == days[1].Side ||
		days[0].Convert != "bytes" || days[1].Convert != "bytes" {
		t.Errorf("the daily series: %v %+v", err, days)
	}
}

func TestLegends_SayWhatTheSeriesSayOfEachLineInTheSameOrder(t *testing.T) {
	for name, c := range map[string]struct {
		series string
		legend []legendKey
	}{"ping": {pingSeries, pingLegend}, "traffic": {trafficSeries, trafficLegend}, "daily": {dailySeries, dailyLegend}} {
		var series []struct {
			Label string `json:"label"`
			Color string `json:"color"`
			Dash  bool   `json:"dash"`
			Style string `json:"style"`
		}

		if err := json.Unmarshal([]byte(c.series), &series); err != nil {
			t.Fatal(err)
		}

		if len(series) != len(c.legend) {
			t.Fatalf("%s: a key for each line: %d lines, %d keys", name, len(series), len(c.legend))
		}

		for i, line := range series {
			if key := c.legend[i]; key.Label != line.Label || key.Color != line.Color || key.Dash != line.Dash || key.Box != (line.Style == "bars") {
				t.Errorf("%s line %d: the chart has %+v, the legend has %+v", name, i, line, key)
			}
		}
	}
}

func TestHostDetailRenderer_ThePingLegendIsOnTheLineOfTheStripLegendWithTheLinesFirst(t *testing.T) {
	page := mustRenderDetail(t, hostState())

	chart := strings.Index(page, `source=ping"`)
	strip := strings.Index(page, `data-states="up,down"`)
	legend := strings.Index(page, `<div class="strip-legend">`)

	if chart < 0 || strip < chart || legend < strip {
		t.Fatalf("the chart, then the strip, then one legend:\n%s", page)
	}

	line := page[legend : legend+strings.Index(page[legend:], "</div>")]
	last := -1

	for _, want := range []string{
		`class="legend-line" style="border-top-color: #1c7ed6"></span>Round trip, average`,
		`class="legend-line dashed" style="border-top-color: #74c0fc"></span>Round trip, lowest`,
		`class="legend-line dashed" style="border-top-color: #1864ab"></span>Round trip, highest`,
		`class="legend-line" style="border-top-color: #e8590c"></span>Packet loss (right axis)`,
		`class="strip-key up"`, `class="strip-key down"`, `class="strip-key nodata"`,
	} {
		at := strings.Index(line, want)

		if at < 0 || at < last {
			t.Errorf("the legend lacks %q, or has it out of order:\n%s", want, line)
		}

		last = at
	}

	// The ping chart has no legend of its own between it and the strip.
	if strings.Contains(page[chart:strip], "chart-legend") {
		t.Error("no legend between the chart and the strip")
	}
}

func TestHostDetailRenderer_TheMarkersHaveNoTextForAnEmptyPeriod(t *testing.T) {
	if strings.Contains(mustRenderDetail(t, hostState()), "data-empty-text") {
		t.Error("the Last IP change block says why there is nothing, so the markers say nothing")
	}
}

func TestHostDetailRenderer_EachInterfaceHasALegendForItsTrafficChart(t *testing.T) {
	page := mustRenderDetail(t, hostState())

	for _, want := range []string{
		`class="legend-line" style="border-top-color: #1c7ed6"></span>Received`,
		`class="legend-line" style="border-top-color: #e8590c"></span>Sent`,
	} {
		if strings.Count(page, want) != 2 {
			t.Errorf("a legend for each of the two interfaces, with %q:\n%s", want, page)
		}
	}
}

func TestHostDetailRenderer_TheTrafficLegendAndTheMarkersLegendAreOneLineUnderTheMarkers(t *testing.T) {
	page := mustRenderDetail(t, hostState())

	chart := strings.Index(page, `source=traffic"`)
	markers := strings.Index(page[chart:], `class="pmaas-markers detail-markers"`) + chart
	legend := strings.Index(page[markers:], `<div class="chart-legend">`) + markers

	if chart < 0 || markers < chart || legend < markers {
		t.Fatalf("the chart, then the markers, then one legend:\n%s", page)
	}

	if strings.Contains(page[chart:markers], "chart-legend") {
		t.Error("no legend between the chart and the markers")
	}

	line := page[legend : legend+strings.Index(page[legend:], "</div>")]
	last := -1

	for _, want := range []string{`</span>Sent `, `</span>Received `, `class="marker-key"></span>IP changed`} {
		at := strings.Index(line, want)

		if at < 0 || at < last {
			t.Errorf("the legend lacks %q, or has it out of order:\n%s", want, line)
		}

		last = at
	}
}

func TestHostDetailRenderer_EachInterfaceHasAChartOfDaysWithItsLegendAndNoTable(t *testing.T) {
	page := mustRenderDetail(t, hostState())

	for _, want := range []string{
		`class="legend-box" style="background: #1c7ed6"></span>Received`, `class="legend-box" style="background: #e8590c"></span>Sent`,
	} {
		if strings.Count(page, want) != 2 {
			t.Errorf("a legend of days for each of the two interfaces, with %q:\n%s", want, page)
		}
	}

	// A range of a day or two has the table of the days instead, which is the first side of a switch, and the chart the second.
	if strings.Count(page, `class="pmaas-switch" data-max-days="3"`) != 2 || strings.Count(page, `class="pmaas-table detail-daily"`) != 2 {
		t.Errorf("a switch between the table and the chart for each of the two interfaces:\n%s", page)
	}

	attribute := page[strings.Index(page, `data-columns="`)+len(`data-columns="`):]
	attribute = html.UnescapeString(attribute[:strings.Index(attribute, `"`)])

	var columns []struct{ Name, Label, Format string }

	if err := json.Unmarshal([]byte(attribute), &columns); err != nil || len(columns) != 3 || columns[0].Format != "day" ||
		columns[1].Name != "bytes_out" || columns[1].Format != "bytes" || columns[2].Name != "bytes_in" || columns[2].Format != "bytes" {
		t.Errorf("the columns of the table of days: %v %q", err, attribute)
	}

	if strings.Index(page, `data-view="short"`) > strings.Index(page, `data-view="long"`) {
		t.Error("the table is on the short side, which comes first")
	}
}
