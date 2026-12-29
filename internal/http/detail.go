package http

import (
	"errors"
	"fmt"
	"io"
	"text/template"

	"github.com/avanha/pmaas-plugin-netmon/entities"
	"github.com/avanha/pmaas-spi"
)

// detailTemplate is the page of a host. Its name is its own, as the template engine caches by name. The interfaces are drawn by the
// page itself, with their counters and their charts, and not by the card the list uses, which has a graph of its own.
var detailTemplate = spi.TemplateInfo{
	Name:   "host_detail",
	Paths:  []string{"templates/detail.htmlt"},
	Styles: []string{"css/detail.css"},
	FuncMap: template.FuncMap{
		"FormatBytes": FormatBytes,
		"FormatBits":  FormatBits,
		"FormatSpeed": FormatSpeed,
	},
}

// pingSeries is the ping round trip time, on the left axis, and the packet loss, on the right, as the chart script reads them (see its
// header). The names are the columns of the ping source. The lowest and highest are dashed and light: they are the extremes of the
// pings of each bucket, around the average. The three round trip times share a scale, and so one axis: a series with a scale of its
// own gets an axis of its own, and three sets of labels take the width the chart needs to line up with the strip below it.
const pingSeries = `[{"name":"rtt_average","label":"Round trip, average","color":"#1c7ed6","axis":"left","scale":"rtt"},` +
	`{"name":"rtt_min","label":"Round trip, lowest","color":"#74c0fc","axis":"left","scale":"rtt","dash":true},` +
	`{"name":"rtt_max","label":"Round trip, highest","color":"#1864ab","axis":"left","scale":"rtt","dash":true},` +
	`{"name":"packet_loss","label":"Packet loss (right axis)","color":"#e8590c","axis":"right"}]`

// legendKey is a line of a chart as its legend shows it: a short line of its color, solid or dashed, and its label.
type legendKey struct {
	Label string
	Color string
	Dash  bool
	// Box says the key is a filled square, for bars, and not a line.
	Box bool
}

// pingLegend is the legend of the ping chart. It says what pingSeries says of each line, in the same order (a test checks that it does,
// and the same of trafficLegend), since the chart script draws no legend of its own.
var pingLegend = []legendKey{
	{Label: "Round trip, average", Color: "#1c7ed6"},
	{Label: "Round trip, lowest", Color: "#74c0fc", Dash: true},
	{Label: "Round trip, highest", Color: "#1864ab", Dash: true},
	{Label: "Packet loss (right axis)", Color: "#e8590c"},
}

// trafficLegend is the legend of the traffic chart of an interface, in the order of trafficSeries.
var trafficLegend = []legendKey{
	{Label: "Sent", Color: "#e8590c"},
	{Label: "Received", Color: "#1c7ed6"},
}

// trafficSeries is the rate received and sent, both on the left axis and one scale, as the chart script reads them. The names are the
// columns of the traffic source, which are in bits per second: the chart shows them in the unit that suits what is in view (convert).
const trafficSeries = `[{"name":"rate_out","label":"Sent","color":"#e8590c","axis":"left","scale":"rate","convert":"bits"},` +
	`{"name":"rate_in","label":"Received","color":"#1c7ed6","axis":"left","scale":"rate","convert":"bits"}]`

// dailySeries is the bytes received and sent on each day, as bars side by side: received on the left of the middle of the day, and sent on
// the right. The names are the columns of the daily source, which are in bytes: the chart shows them in the unit that suits what is in view.
const dailySeries = `[{"name":"bytes_out","label":"Sent","color":"#e8590c","axis":"left","scale":"bytes","style":"bars","side":"left","convert":"bytes"},` +
	`{"name":"bytes_in","label":"Received","color":"#1c7ed6","axis":"left","scale":"bytes","style":"bars","side":"right","convert":"bytes"}]`

// dailyLegend is the legend of the chart of days, in the order of dailySeries.
var dailyLegend = []legendKey{
	{Label: "Sent", Color: "#e8590c", Box: true},
	{Label: "Received", Color: "#1c7ed6", Box: true},
}

// detailInterface is an interface on the page of its host: its data, and where its charts, markers and totals get their data. An interface that has no
// entity id, because it could not be registered, has no charts.
type detailInterface struct {
	Interface     *hostInterfaceWithRenderer
	TrafficPath   string
	DailyPath     string
	IpChangesPath string
	TotalsPath    string
}

// detailPage is what the detail template is given.
type detailPage struct {
	EntityId string
	Name     string

	// CurrentPath, PingPath and StatePath are where the numbers, the chart and the strip of the page get their data.
	CurrentPath string
	PingPath    string
	StatePath   string
	PingSeries  string
	PingLegend  []legendKey

	// Interfaces are the interfaces of the host, in order of name.
	Interfaces []detailInterface

	// TrafficSeries and DailySeries describe the two charts of each interface, and the legends are theirs.
	TrafficSeries string
	TrafficLegend []legendKey
	DailySeries   string
	// DailyColumns is the table of days that a short range has instead of the chart, as the page's script reads it.
	DailyColumns string
	DailyLegend  []legendKey
}

// hostDetailRendererFactory makes the renderer of the page of a host. It is given a spi.EntityDetail, whose value is the host with its
// interfaces.
func (h *Handler) hostDetailRendererFactory() (spi.EntityRenderer, error) {
	page, err := h.container.GetTemplate(&detailTemplate)

	if err != nil {
		return spi.EntityRenderer{}, fmt.Errorf("unable to load detail template: %w", err)
	}

	renderer := func(w io.Writer, entity any) error {
		detail, ok := entity.(spi.EntityDetail)

		if !ok {
			return errors.New("item is not an instance of EntityDetail")
		}

		host, ok := detail.Value.(*hostWithInterfaces)

		if !ok {
			return fmt.Errorf("the value of the detail is not a host: %T", detail.Value)
		}

		if _, err := io.WriteString(w, `<div class="netmon-detail">`); err != nil {
			return err
		}

		if err := page.Instance.Execute(w, detailPage{
			EntityId: detail.EntityId, Name: detail.Name, CurrentPath: spi.EntityDataPath(detail.EntityId, entities.CurrentSource),
			PingPath: spi.EntityDataPath(detail.EntityId, entities.PingSource), StatePath: spi.EntityDataPath(detail.EntityId, entities.StateSource),
			PingSeries: pingSeries, PingLegend: pingLegend, Interfaces: detailInterfaces(host.Interfaces), TrafficSeries: trafficSeries, TrafficLegend: trafficLegend, DailySeries: dailySeries, DailyColumns: dailyColumns, DailyLegend: dailyLegend,
		}); err != nil {
			return fmt.Errorf("unable to execute detail template: %w", err)
		}

		_, err := io.WriteString(w, `</div>`)

		return err
	}

	return spi.EntityRenderer{StreamingRenderFunc: renderer, Styles: page.Styles, Scripts: page.Scripts}, nil
}

// detailInterfaces are the interfaces as the page shows them, with the paths of their charts' data.
func detailInterfaces(interfaces []*hostInterfaceWithRenderer) []detailInterface {
	result := make([]detailInterface, len(interfaces))

	for i, item := range interfaces {
		result[i] = detailInterface{Interface: item}

		if id := item.NetInterface.PmaasEntityId; id != "" {
			result[i].TrafficPath = spi.EntityDataPath(id, entities.TrafficSource)
			result[i].DailyPath = spi.EntityDataPath(id, entities.InterfaceDailySource)
			result[i].IpChangesPath = spi.EntityDataPath(id, entities.IpChangesSource)
			result[i].TotalsPath = spi.EntityDataPath(id, entities.InterfaceTotalsSource)
		}
	}

	return result
}

// dailyColumns is the table of days that a range of a day or two has instead of the bar chart: the day, and the data received and sent.
const dailyColumns = `[{"name":"time","label":"Day","format":"day"},{"name":"bytes_out","label":"Sent","format":"bytes"},{"name":"bytes_in","label":"Received","format":"bytes"}]`
