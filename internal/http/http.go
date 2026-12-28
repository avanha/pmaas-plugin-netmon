package http

import (
	"embed"
	"fmt"
	"math"
	"net/http"
	"reflect"
	"slices"
	"sort"
	"text/template"
	"time"

	"strconv"

	"github.com/avanha/pmaas-plugin-netmon/data"
	"github.com/avanha/pmaas-plugin-netmon/internal/common"
	"github.com/avanha/pmaas-spi"
)

//go:embed content/static content/templates
var contentFS embed.FS

func RenderHostInterface(interfaceWithRenderer *hostInterfaceWithRenderer) (string, error) {
	return interfaceWithRenderer.Renderer(&interfaceWithRenderer.NetInterface)
}

// RenderRateGraph draws a bar for each entry of the rate series. known says whether each entry holds a rate: one that
// does not is a gap in the data, drawn as an empty column that says so, and is not the same as a rate of zero.
func RenderRateGraph(known []bool, data ...[]uint64) (string, error) {
	if len(data) < 2 {
		return "", fmt.Errorf("RenderRateGraph needs two series, got %d", len(data))
	}

	result := "<div class=\"bar-graph\">"
	maxValue := uint64(0)

	for i := 0; i < len(data); i++ {
		if len(data[i]) != len(known) {
			return "", fmt.Errorf("series %d has %d entries for %d known flags", i, len(data[i]), len(known))
		}

		for j, value := range data[i] {
			if known[j] && value > maxValue {
				maxValue = value
			}
		}
	}

	for i := range known {
		if !known[i] {
			result += "<div class=\"bar-container gap\">"
			result += "<span class=\"data-label\">No data</span>"
			result += "<div class=\"bar-overlay\"> </div>"
			result += "</div>"

			continue
		}

		result += "<div class=\"bar-container\">"
		result += fmt.Sprintf("<span class=\"data-label\">Tx: %s Rx: %s</span>",
			FormatBits(data[0][i]), FormatBits(data[1][i]))

		for j := 0; j < len(data); j++ {
			height := 0

			if maxValue > 0 {
				height = int(float32(data[j][i]) / float32(maxValue) * float32(100))
			}

			result += fmt.Sprintf("<div class=\"bar series-%d\" style=\"height: %d%%;\"> </div>", j, height)
		}

		result += "<div class=\"bar-overlay\"> </div>"
		result += "</div>"
	}

	result += "</div>"

	return result, nil
}

var dataSizeSuffixes = []string{"B", "KiB", "MiB", "GiB", "TiB", "PiB", "EiB", "ZiB", "YiB"}
var dataRateSuffixes = []string{"b", "kb", "Mb", "Gb", "Tb", "Pb", "Eb", "Zb", "Yb"}

func FormatBits(bytes uint64) string {
	const unit uint64 = 1000

	bits := bytes * 8

	if bits < unit {
		return fmt.Sprintf("%d b", bits)
	}

	div, exp := unit, 0

	for n := bits / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}

	return fmt.Sprintf("%.1f %s", float64(bits)/float64(div), dataRateSuffixes[exp+1])
}

// FormatSpeed is the speed of a link, given in bits per second. An agent that cannot count past 32 bits says 4294967295 for any link
// that is at least that fast, which is not a speed but a limit, and no speed is not known.
func FormatSpeed(bitsPerSecond uint64) string {
	switch {
	case bitsPerSecond == 0:
		return "Unknown"
	case bitsPerSecond >= math.MaxUint32:
		return "At least " + FormatBits(math.MaxUint32/8) + "ps"
	default:
		return FormatBits(bitsPerSecond/8) + "ps"
	}
}

func FormatBytes(bytes uint64) string {
	const unit uint64 = 1024

	if bytes < unit {
		return fmt.Sprintf("%d B", bytes)
	}

	div, exp := unit, 0

	for n := bytes / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}

	return fmt.Sprintf("%.1f %s", float64(bytes)/float64(div), dataSizeSuffixes[exp+1])
}

func FormatDuration(duration time.Duration) string {
	days := duration / (24 * time.Hour)
	duration %= 24 * time.Hour
	daysWord := "Days"

	if days == 1 {
		daysWord = "Day"
	}

	hours := duration / time.Hour
	duration %= time.Hour
	hoursWord := "Hours"

	if hours == 1 {
		hoursWord = "Hour"
	}

	minutes := duration / time.Minute
	duration %= time.Minute
	minutesWord := "Minutes"

	if minutes == 1 {
		minutesWord = "Minute"
	}

	seconds := duration / time.Second
	secondsWord := "Seconds"

	if seconds == 1 {
		secondsWord = "Second"
	}

	return fmt.Sprintf(
		"%d %s %d %s %d %s %d %s",
		days, daysWord, hours, hoursWord, minutes, minutesWord, seconds, secondsWord)
}

// FormatShortDuration formats a short (max seconds) time.Duration into a compact string.
// Displays at most 2 decimal digits, but only when the whole number is less than 10.
// The fractional value is truncated to 2 digits (not rounded).
func FormatShortDuration(duration time.Duration) string {
	sec := duration.Seconds()
	if sec >= 1 {
		if sec >= 10 {
			return fmt.Sprintf("%.0fs", sec)
		}
		// Format with max 2 decimals, removing trailing zeros
		return strconv.FormatFloat(sec, 'f', 2, 64) + "s"
	}

	// We use floating-point milliseconds to accurately capture fractions
	millis := float64(duration.Microseconds()) / 1000.0
	if millis >= 1 {
		if millis >= 10 {
			return fmt.Sprintf("%.0fms", millis)
		}
		return strconv.FormatFloat(millis, 'f', 2, 64) + "ms"
	}

	return fmt.Sprintf("%dμs", duration.Microseconds())
}

func FormatReachability(value int) string {
	switch value {
	case data.ReachabilityUnreachable:
		return "Down"
	case data.ReachabilityReachable:
		return "Up"
	case data.ReachabilityUnknown:
		return "Unknown"
	default:
		return "Unknown"
	}
}

func ReachabilityClass(value int) string {
	switch value {
	case data.ReachabilityUnreachable:
		return "unreachable"
	case data.ReachabilityReachable:
		return "reachable"
	case data.ReachabilityUnknown:
		return "unknown"
	default:
		return "unknown"
	}
}

var hostTemplate = spi.TemplateInfo{
	Name:   "host",
	Paths:  []string{"templates/host.htmlt"},
	Styles: slices.Concat([]string{"css/host.css"}, netInterfaceTemplate.Styles),
	FuncMap: template.FuncMap{
		"RenderHostInterface": RenderHostInterface,
		"FormatDuration":      FormatDuration,
		"FormatShortDuration": FormatShortDuration,
		"FormatReachability":  FormatReachability,
		"ReachabilityClass":   ReachabilityClass,
	},
}

var netInterfaceTemplate = spi.TemplateInfo{
	Name:   "net_interface",
	Paths:  []string{"templates/net_interface.htmlt"},
	Styles: []string{"css/net_interface.css"},
	FuncMap: template.FuncMap{
		"FormatBytes":     FormatBytes,
		"FormatBits":      FormatBits,
		"RenderRateGraph": RenderRateGraph,
	},
}

type Handler struct {
	container   spi.IPMAASContainer
	entityStore common.EntityStore
}

func NewHandler() *Handler {
	return &Handler{}
}

func (h *Handler) Init(container spi.IPMAASContainer, entityStore common.EntityStore) {
	h.container = container
	h.entityStore = entityStore
	container.ProvideContentFS(&contentFS, "content")
	container.EnableStaticContent("static")
	container.AddRoute("", h.handleHttpListRequest)
	container.RegisterEntityRenderer(
		reflect.TypeOf((*hostWithInterfaces)(nil)).Elem(),
		h.hostDataRendererFactory)
	container.RegisterEntityRenderer(
		reflect.TypeOf((*data.NetInterfaceData)(nil)).Elem(),
		h.netInterfaceDataRendererFactory)
	// The page of a host, which the charts and numbers of come from the data sources of the host and its interfaces.
	container.RegisterEntityDetailRenderer(
		reflect.TypeOf((*hostWithInterfaces)(nil)).Elem(),
		h.hostDetailRendererFactory)
}

// newHostWithInterfaces is what the list and the page of a host are drawn from: the host's state, with its interfaces in order of
// name, each drawn by the renderer, and the path of the host's page if it has an id.
func newHostWithInterfaces(state data.HostData, interfaceRenderer spi.EntityRenderFunc) *hostWithInterfaces {
	host := hostWithInterfaces{
		HostData:       state,
		RelativeUptime: time.Duration(state.UptimeSeconds) * time.Second,
		Interfaces:     make([]*hostInterfaceWithRenderer, len(state.NetInterfaceDataList)),
	}

	if state.PmaasEntityId != "" {
		host.PagePath = spi.EntityPath(state.PmaasEntityId)
	}

	for j := range state.NetInterfaceDataList {
		host.Interfaces[j] = &hostInterfaceWithRenderer{NetInterface: state.NetInterfaceDataList[j], Renderer: interfaceRenderer}
	}

	sort.SliceStable(host.Interfaces, func(i, j int) bool {
		return host.Interfaces[i].NetInterface.Name < host.Interfaces[j].NetInterface.Name
	})

	return &host
}

// HostView is the value of the view of a host (see spi.EntityView), which is what its page is drawn from, made from the state of the
// host and its interfaces. It runs on the plugin goroutine, where the state is read.
func (h *Handler) HostView(state data.HostData) (any, error) {
	interfaceRenderer, err := h.netInterfaceDataRendererFactory()

	if err != nil {
		return nil, fmt.Errorf("unable to make the interface renderer: %w", err)
	}

	return newHostWithInterfaces(state, interfaceRenderer.RenderFunc), nil
}

func (h *Handler) handleHttpListRequest(writer http.ResponseWriter, request *http.Request) {
	result, err := h.entityStore.GetStatusAndEntities()

	if err != nil {
		panic(fmt.Errorf("netmon handleHttpListRequest: Error retrieving entities: %w", err))
	}

	sort.SliceStable(result.Hosts, func(i, j int) bool {
		return result.Hosts[i].Name < result.Hosts[j].Name
	})

	interfaceRenderer, err := h.netInterfaceDataRendererFactory()

	if err != nil {
		panic(fmt.Errorf("netmon handleHttpListRequest: Error retrieving NetInterfaceData renderer: %w", err))
	}

	// Convert the slice of structs to a slice of any
	entityListSize := len(result.Hosts)
	entityPointers := make([]any, entityListSize)

	for i := 0; i < entityListSize; i++ {
		entityPointers[i] = newHostWithInterfaces(result.Hosts[i], interfaceRenderer.RenderFunc)
	}

	h.container.RenderList(
		writer,
		request,
		spi.RenderListOptions{
			Title:   "netmon",
			Masonry: true,
			//Header: &result.Status,
		},
		entityPointers)
}

func (h *Handler) hostDataRendererFactory() (spi.EntityRenderer, error) {
	return spi.TemplateBasedRendererFactory(
		h.container,
		&hostTemplate,
		func(entity any) bool {
			_, ok := entity.(*hostWithInterfaces)
			return ok
		},
		"*hostWithInterfaces")
}

func (h *Handler) netInterfaceDataRendererFactory() (spi.EntityRenderer, error) {
	return spi.TemplateBasedRendererFactory(
		h.container,
		&netInterfaceTemplate,
		func(entity any) bool {
			_, ok := entity.(*data.NetInterfaceData)
			return ok
		},
		"*data.NetInterfaceData")
}
