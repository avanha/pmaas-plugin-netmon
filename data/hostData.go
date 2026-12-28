package data

import (
	"reflect"
	"time"
)

const (
	ReachabilityUnknown = iota
	ReachabilityReachable
	ReachabilityUnreachable
)

type HostData struct {
	// PmaasEntityId is the id of the host as an entity, which its page and the data of its charts are asked for by. It is not stored.
	PmaasEntityId                 string
	Name                          string
	IpAddress                     string
	LastUpdateTime                time.Time `track:"always"`
	SnmpStatus                    string
	UptimeSeconds                 uint64 `track:"always"`
	PingStatus                    string
	PingPacketsSent               int
	PingPacketLoss                float64       `track:"always"`
	PingRttAverage                time.Duration `track:"always,dataType=bigint"`
	PingRttMin                    time.Duration `track:"always,dataType=bigint"`
	PingRttMax                    time.Duration `track:"always,dataType=bigint"`
	PingRttStdDev                 time.Duration `track:"always,dataType=bigint"`
	PingUnreachableStartCount     int
	LastPingUnreachableStartTime  time.Time `track:"onchange"`
	LastPingReachableStartTime    time.Time `track:"onchange"`
	LastPingPartialPacketLossTime time.Time `track:"onchange"`
	NetInterfaceDataList          []NetInterfaceData
	Reachability                  int       `track:"always,dataType=int"`
	LastReachabilityChangeTime    time.Time `track:"onchange"`
	UnreachableStartCount         int
	LastUnreachableStartTime      time.Time `track:"onchange"`
}

var HostDataType = reflect.TypeOf((*HostData)(nil)).Elem()

// HostDataToInsertArgs returns the values of the tracked fields, in the order the fields are declared in HostData. The
// event markers are stored only when they change, and a marker that has never been set is stored as NULL.
func HostDataToInsertArgs(genericDataPointer *any) ([]any, error) {
	data := (*genericDataPointer).(HostData)
	args := []any{
		data.LastUpdateTime,
		data.UptimeSeconds,
		data.PingPacketLoss,
		int64(data.PingRttAverage),
		int64(data.PingRttMin),
		int64(data.PingRttMax),
		int64(data.PingRttStdDev),
		timeOrNil(data.LastPingUnreachableStartTime),
		timeOrNil(data.LastPingReachableStartTime),
		timeOrNil(data.LastPingPartialPacketLossTime),
		data.Reachability,
		timeOrNil(data.LastReachabilityChangeTime),
		timeOrNil(data.LastUnreachableStartTime),
	}

	return args, nil
}

// timeOrNil is the stored form of a time that may never have happened.
func timeOrNil(t time.Time) any {
	if t.IsZero() {
		return nil
	}

	return t
}
