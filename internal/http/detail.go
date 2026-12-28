package http

import (
	"errors"
	"fmt"
	"io"
	"text/template"

	"github.com/avanha/pmaas-plugin-netmon/entities"
	"github.com/avanha/pmaas-spi"
)

// detailTemplate is the page of a host. Its name is its own, as the template engine caches by name. It draws the interfaces' cards
// with the same renderer as the list does.
var detailTemplate = spi.TemplateInfo{
	Name:   "host_detail",
	Paths:  []string{"templates/detail.htmlt"},
	Styles: append([]string{"css/detail.css"}, netInterfaceTemplate.Styles...),
	FuncMap: template.FuncMap{
		"RenderHostInterface": RenderHostInterface,
	},
}

// pingSeries is the ping round trip time, on the left axis, and the packet loss, on the right, as the chart script reads them (see its
// header). The names are the columns of the ping source. The lowest and highest are dashed and light: they are the extremes of the
// pings of each bucket, around the average.
const pingSeries = `[{"name":"rtt_average","label":"Round trip, average","color":"#1c7ed6","axis":"left"},` +
	`{"name":"rtt_min","label":"Round trip, lowest","color":"#74c0fc","axis":"left","dash":true},` +
	`{"name":"rtt_max","label":"Round trip, highest","color":"#1864ab","axis":"left","dash":true},` +
	`{"name":"packet_loss","label":"Packet loss","color":"#e8590c","axis":"right"}]`

// detailPage is what the detail template is given.
type detailPage struct {
	EntityId string
	Name     string

	// CurrentPath, PingPath and StatePath are where the numbers, the chart and the strip of the page get their data.
	CurrentPath string
	PingPath    string
	StatePath   string
	PingSeries  string

	// Interfaces are the interfaces of the host, in order of name.
	Interfaces []*hostInterfaceWithRenderer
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
			PingSeries: pingSeries, Interfaces: host.Interfaces,
		}); err != nil {
			return fmt.Errorf("unable to execute detail template: %w", err)
		}

		_, err := io.WriteString(w, `</div>`)

		return err
	}

	return spi.EntityRenderer{StreamingRenderFunc: renderer, Styles: page.Styles, Scripts: page.Scripts}, nil
}
