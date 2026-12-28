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
