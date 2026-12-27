package common

import "testing"

func TestIfData_PacketCounts32BitFallbackUsesTheMatchingDirection(t *testing.T) {
	d := IfData{InUcastPkts: 111, OutUcastPkts: 222}

	if d.GetAllInPackets() != 111 {
		t.Errorf("in packets: expected 111, got %d", d.GetAllInPackets())
	}

	if d.GetAllOutPackets() != 222 {
		t.Errorf("out packets must come from the out counter, got %d", d.GetAllOutPackets())
	}
}

func TestIfData_PacketCountsPreferTheHighCapacityCounters(t *testing.T) {
	d := IfData{
		InUcastPkts: 1, OutUcastPkts: 2,
		HCInUcastPkts: 10, HCInMulticastPkts: 5, HCInBroadcastPkts: 1,
		HCOutUcastPkts: 20, HCOutMulticastPkts: 6, HCOutBroadcastPkts: 2,
	}

	if d.GetAllInPackets() != 16 || d.GetAllOutPackets() != 28 {
		t.Errorf("unexpected packet counts in=%d out=%d", d.GetAllInPackets(), d.GetAllOutPackets())
	}
}
