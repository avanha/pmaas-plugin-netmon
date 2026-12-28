package netinterface

import (
	"log/slog"
	"net"
	"slices"
	"testing"
	"time"

	"github.com/avanha/pmaas-plugin-netmon/data"
	netmonevents "github.com/avanha/pmaas-plugin-netmon/events"
	"github.com/avanha/pmaas-plugin-netmon/internal/common"
	"github.com/avanha/pmaas-spi/tracking"
)

func TestUpdateDailyTotals_SameDay(t *testing.T) {
	n := &NetInterface{}
	n.data.CurrentDayIndex = 0

	// 10 seconds elapsed, 100 bytes in, 200 bytes out
	now := time.Date(2023, 10, 10, 12, 0, 10, 0, time.UTC)
	n.updateDailyTotals(now, 10, 100, 200)

	if n.data.DailyBytesIn[0] != 100 {
		t.Errorf("Expected 100 DailyBytesIn, got %d", n.data.DailyBytesIn[0])
	}
	if n.data.DailyBytesOut[0] != 200 {
		t.Errorf("Expected 200 DailyBytesOut, got %d", n.data.DailyBytesOut[0])
	}
	if n.data.CurrentDayIndex != 0 {
		t.Errorf("Expected CurrentDayIndex 0, got %d", n.data.CurrentDayIndex)
	}
}

func TestUpdateDailyTotals_CrossMidnight(t *testing.T) {
	n := &NetInterface{}
	n.data.CurrentDayIndex = 0

	// Interval starts 5 seconds before midnight, ends 5 seconds after midnight. Total 10 seconds.
	// 100 bytes in, 200 out total -> 10 bytes/sec in, 20 bytes/sec out
	// 5 seconds in day 0 (50 in, 100 out)
	// 5 seconds in day 1 (50 in, 100 out)
	now := time.Date(2023, 10, 11, 0, 0, 5, 0, time.UTC)
	n.updateDailyTotals(now, 10, 100, 200)

	if n.data.DailyBytesIn[0] != 50 {
		t.Errorf("Expected Day 0 DailyBytesIn 50, got %d", n.data.DailyBytesIn[0])
	}
	if n.data.DailyBytesOut[0] != 100 {
		t.Errorf("Expected Day 0 DailyBytesOut 100, got %d", n.data.DailyBytesOut[0])
	}

	if n.data.CurrentDayIndex != 1 {
		t.Errorf("Expected CurrentDayIndex 1, got %d", n.data.CurrentDayIndex)
	}
	if n.data.DailyBytesIn[1] != 50 {
		t.Errorf("Expected Day 1 DailyBytesIn 50, got %d", n.data.DailyBytesIn[1])
	}
	if n.data.DailyBytesOut[1] != 100 {
		t.Errorf("Expected Day 1 DailyBytesOut 100, got %d", n.data.DailyBytesOut[1])
	}
}

func TestUpdateDailyTotals_CrossMultipleMidnights(t *testing.T) {
	n := &NetInterface{}
	n.data.CurrentDayIndex = 0

	// interval covers exactly 48 hours (172800 seconds)
	// starts at midnight, spans exactly two full days.
	// 172800 bytes in, 345600 out -> 1 byte/sec in, 2 bytes/sec out
	// Day 0: 86400 in, 172800 out
	// Day 1: 86400 in, 172800 out
	now := time.Date(2023, 10, 12, 0, 0, 0, 0, time.UTC)
	n.updateDailyTotals(now, 172800, 172800, 345600)

	if n.data.CurrentDayIndex != 2 {
		t.Errorf("Expected CurrentDayIndex 2, got %d", n.data.CurrentDayIndex)
	}

	if n.data.DailyBytesIn[0] != 86400 {
		t.Errorf("Expected Day 0 DailyBytesIn 86400, got %d", n.data.DailyBytesIn[0])
	}
	if n.data.DailyBytesIn[1] != 86400 {
		t.Errorf("Expected Day 1 DailyBytesIn 86400, got %d", n.data.DailyBytesIn[1])
	}
}

func TestUpdateDailyTotals_RolloverHistoryIndex(t *testing.T) {
	n := &NetInterface{}
	// Set index to the end of the history buffer
	n.data.CurrentDayIndex = 63 // NetInterfaceDailyHistorySize - 1
	n.data.DailyBytesIn[63] = 10

	// interval crosses midnight, jumping to the next day
	now := time.Date(2023, 10, 11, 0, 0, 5, 0, time.UTC)
	n.updateDailyTotals(now, 10, 100, 200)

	// Day 63 should get the first 5 seconds
	if n.data.DailyBytesIn[63] != 60 { // 10 original + 50 new
		t.Errorf("Expected Day 63 DailyBytesIn 60, got %d", n.data.DailyBytesIn[63])
	}

	// The next day should rollover to index 0
	if n.data.CurrentDayIndex != 0 {
		t.Errorf("Expected CurrentDayIndex to rollover to 0, got %d", n.data.CurrentDayIndex)
	}
	if n.data.DailyBytesIn[0] != 50 {
		t.Errorf("Expected Day 0 DailyBytesIn 50, got %d", n.data.DailyBytesIn[0])
	}
}

func TestUpdateErrorStats_EventCarriesTheNewValueOfEachDirection(t *testing.T) {
	n := &NetInterface{}
	n.data.ErrorsIn, n.data.ErrorsOut = 1, 2
	var events []any

	n.updateErrorStats(&common.IfData{InErrors: 10, OutErrors: 20}, &netmonevents.HostInterfaceEvent{}, &events)

	if len(events) != 1 {
		t.Fatalf("expected one event, got %d", len(events))
	}

	event := events[0].(netmonevents.HostInterfaceErrorStatsChangeEvent)

	if event.OldErrorsIn != 1 || event.NewErrorsIn != 10 || event.OldErrorsOut != 2 || event.NewErrorsOut != 20 {
		t.Errorf("unexpected event %+v", event)
	}

	if n.data.ErrorsIn != 10 || n.data.ErrorsOut != 20 {
		t.Errorf("the stored errors should be updated: %+v", n.data)
	}
}

func TestIpAddressSortFunc_OrdersByVersionThenAddressWhateverTheRepresentation(t *testing.T) {
	entry := func(version int32, text string) common.IpMapEntry {
		return common.IpMapEntry{IpVersion: version, Address: net.ParseIP(text)}
	}

	entries := []common.IpMapEntry{
		entry(6, "fe80::1"),
		entry(4, "192.168.1.1"),
		entry(6, "2001:db8::1"),
		entry(4, "10.0.0.1"),
	}
	slices.SortFunc(entries, IpAddressSortFunc)

	var got []string

	for _, e := range entries {
		got = append(got, e.Address.String())
	}

	expected := []string{"10.0.0.1", "192.168.1.1", "2001:db8::1", "fe80::1"}

	if !slices.Equal(got, expected) {
		t.Fatalf("IPv4 must come before IPv6, each in address order: expected %v, got %v", expected, got)
	}

	four := common.IpMapEntry{IpVersion: 4, Address: net.IP{10, 0, 0, 1}}
	sixteen := entry(4, "10.0.0.1")

	if IpAddressSortFunc(four, sixteen) != 0 {
		t.Error("an IPv4 address held as 4 bytes must sort the same as one held as 16")
	}
}

func TestRestore_AddressListStoredInAnOlderOrderDoesNotLookLikeAChange(t *testing.T) {
	n := &NetInterface{}
	// An older version could leave an IPv6 address ahead of the IPv4 ones.
	stored := data.NetInterfaceData{IpAddresses: []net.IP{net.ParseIP("2001:db8::1"), net.ParseIP("192.168.1.1")}}

	n.applyRestored(restoredState{last: tracking.DataSample{LastUpdateTime: time.Now(), Data: stored}})

	if n.data.IpAddresses[0].String() != "192.168.1.1" {
		t.Fatalf("restored addresses must be in the current order, got %v", n.data.IpAddresses)
	}

	var events []any
	ifData := &common.IfData{IpAddresses: []common.IpMapEntry{
		{IpVersion: 6, Address: net.ParseIP("2001:db8::1")},
		{IpVersion: 4, Address: net.ParseIP("192.168.1.1")},
	}}

	n.updateIpAddresses(ifData, &netmonevents.HostInterfaceEvent{}, &events)

	if len(events) != 0 {
		t.Errorf("the same addresses must not raise an address change event: %v", events)
	}
}

func TestUpdateTrafficStats_ADeviceThatHasHadHighCapacityCountersIsNotReadFromTheLowOnesWhenAPollLacksThem(t *testing.T) {
	const big = 140_000_000_000

	n := &NetInterface{log: slog.Default(), id: "eth0"}
	n.data.LastUpdateTime = time.Date(2026, 12, 9, 20, 52, 41, 0, time.UTC)
	var events []any

	n.updateTrafficStats(time.Time{}, &common.IfData{HCInOctets: big, HCOutOctets: big, InOctets: 1, OutOctets: 1}, &netmonevents.HostInterfaceEvent{}, &events)

	if !n.highCapacity || n.data.BytesIn != big {
		t.Fatalf("the device has them: %+v", n.data)
	}

	// The next poll has only the counters of 32 bits, which are the lowest bits of the others.
	previous := n.data.LastUpdateTime
	n.data.LastUpdateTime = previous.Add(65 * time.Second)
	events = nil

	n.updateTrafficStats(previous, &common.IfData{InOctets: uint32(big % (1 << 32)), OutOctets: uint32(big % (1 << 32))}, &netmonevents.HostInterfaceEvent{}, &events)

	if n.data.BytesIn != big || n.data.BytesOut != big || len(events) != 0 {
		t.Errorf("the counters are as they were, and nothing happened: %+v %v", n.data, events)
	}

	// The next one that has them is counted from the last that did.
	previous = n.data.LastUpdateTime
	n.data.LastUpdateTime = previous.Add(55 * time.Second)

	n.updateTrafficStats(previous, &common.IfData{HCInOctets: big + 1000, HCOutOctets: big + 2000}, &netmonevents.HostInterfaceEvent{}, &events)

	if n.data.BytesIn != big+1000 || n.data.BytesOut != big+2000 {
		t.Errorf("counted again: %+v", n.data)
	}
}

func TestUpdateTrafficStats_ADeviceWithOnlyLowCountersIsReadFromThem(t *testing.T) {
	n := &NetInterface{log: slog.Default(), id: "eth0"}
	var events []any

	n.updateTrafficStats(time.Time{}, &common.IfData{InOctets: 500, OutOctets: 700}, &netmonevents.HostInterfaceEvent{}, &events)

	if n.highCapacity || n.data.BytesIn != 500 || n.data.BytesOut != 700 {
		t.Errorf("a device that has no 64-bit counters has the others: %+v", n.data)
	}
}

func TestApplyRestored_CountersAboveWhat32BitsHoldSayTheDeviceHasHighCapacityOnes(t *testing.T) {
	n := &NetInterface{log: slog.Default()}

	n.applyRestored(restoredState{last: tracking.DataSample{Data: data.NetInterfaceData{BytesIn: 5_000_000_000}}})

	if !n.highCapacity {
		t.Error("a counter that has been above 32 bits is a 64-bit counter")
	}

	other := &NetInterface{log: slog.Default()}

	other.applyRestored(restoredState{last: tracking.DataSample{Data: data.NetInterfaceData{BytesIn: 5}}})

	if other.highCapacity {
		t.Error("nothing says it has")
	}
}
