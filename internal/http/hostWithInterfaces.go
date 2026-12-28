package http

import (
	"time"

	"github.com/avanha/pmaas-plugin-netmon/data"
)

type hostWithInterfaces struct {
	data.HostData
	RelativeUptime time.Duration
	// PagePath is the path of the host's page, or empty if it has none.
	PagePath   string
	Interfaces []*hostInterfaceWithRenderer
}
