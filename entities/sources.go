package entities

// The data sources of the page of a host, which its charts and numbers ask for.
const (
	// CurrentSource is the live state of the host: whether it is reachable and since when, its uptime, and its last ping.
	CurrentSource = "current"
	// PingSource is the ping round trip time (average, lowest and highest) and the packet loss over the range.
	PingSource = "ping"
	// StateSource is when the host was reachable, as a strip: a row for each stretch, with its state and end.
	StateSource = "state"
)

// The data sources of an interface. They are asked for by the page of its host, which shows the interface's charts.
const (
	// TrafficSource is the rate the interface received and sent over the range, in megabits per second.
	TrafficSource = "traffic"
	// InterfaceDailySource is the bytes the interface received and sent on each day of the range.
	InterfaceDailySource = "interface_daily"
	// IpChangesSource is a row for each time the addresses of the interface changed in the range, with the new addresses as its label.
	IpChangesSource = "ip_changes"
	// InterfaceTotalsSource is what the interface received and sent, and its errors and discards, over the range, in one row.
	InterfaceTotalsSource = "interface_totals"
)
