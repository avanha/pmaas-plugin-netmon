package netinterface

import (
	"bytes"
	"cmp"
	"fmt"
	"log/slog"
	"net"
	"slices"
	"time"

	"github.com/avanha/pmaas-plugin-netmon/config"
	"github.com/avanha/pmaas-plugin-netmon/data"
	"github.com/avanha/pmaas-plugin-netmon/entities"
	netmonevents "github.com/avanha/pmaas-plugin-netmon/events"
	"github.com/avanha/pmaas-plugin-netmon/internal/common"
	"github.com/avanha/pmaas-plugin-netmon/internal/traffic"
	"github.com/avanha/pmaas-spi"
	spicommon "github.com/avanha/pmaas-spi/common"
	"github.com/avanha/pmaas-spi/events"
	"github.com/avanha/pmaas-spi/tracking"

	commonslices "github.com/avanha/pmaas-common/slices"
)

func CreateNetInterface(log *slog.Logger, hostId string,
	id string, trackingConfig tracking.Config, netInterface config.NetInterface, container spi.IPMAASContainer) *NetInterface {
	return &NetInterface{
		log:            log,
		container:      container,
		id:             id,
		hostId:         hostId,
		config:         netInterface,
		trackingConfig: trackingConfig,
		data: data.NetInterfaceData{
			Name: netInterface.TrackingName(),
		},
		onAddressChangeListeners: netInterface.OnAddressChangeListeners(),
	}
}

type NetInterface struct {
	log                                         *slog.Logger
	container                                   spi.IPMAASContainer
	id                                          string
	hostId                                      string
	trackingConfig                              tracking.Config
	config                                      config.NetInterface
	data                                        data.NetInterfaceData
	pmaasEntityId                               string
	hostPmaasEntityId                           string
	stub                                        *stub
	onAddressChangeListeners                    []func(event netmonevents.HostInterfaceAddressChangeEvent)
	onAddressChangeListenersEventReceiverHandle int
	restore                                     tracking.RestoreCoordinator
	// historyRepo is the repo of the interface's history, set on the plugin goroutine, and nil if it has none.
	historyRepo tracking.TrackableHistoryRepo
	// baselineTime is when the state restored from history was sampled. It stands in for the update time until the
	// first poll, so that the first poll measures the traffic since then, and the interface does not look as if it had
	// been polled before it has been.
	baselineTime time.Time
	// highCapacity is whether the device has been seen to have 64-bit counters, which are used from then on. A poll that does not have
	// them then is not a device that has none, it is an answer that was cut short, and its 32-bit counters, which are the lowest 32 bits
	// of the others, would look like a counter that went back and then forward again.
	highCapacity bool
}

func (n *NetInterface) Id() string {
	return n.id
}

func (n *NetInterface) TrackingConfig() tracking.Config {
	return n.trackingConfig
}

func (n *NetInterface) Data() tracking.DataSample {
	return tracking.DataSample{
		LastUpdateTime: n.data.LastUpdateTime,
		Data:           n.data,
	}
}

// InterfaceData is the state of the interface, with its PMAAS id, which a page needs to ask for its data.
func (n *NetInterface) InterfaceData() data.NetInterfaceData {
	state := n.data
	state.PmaasEntityId = n.pmaasEntityId

	return state
}

// HistoryRepo is the repo of the interface's history, or nil if it has none. It runs on the plugin goroutine.
func (n *NetInterface) HistoryRepo() tracking.TrackableHistoryRepo {
	return n.historyRepo
}

func (n *NetInterface) PmaasEntityId() string {
	return n.pmaasEntityId
}

func (n *NetInterface) ClearPmaasEntityId() {
	n.pmaasEntityId = ""
}

func (n *NetInterface) SetPmaasEntityId(pmaasEntityId string) {
	if n.pmaasEntityId != "" {
		panic(fmt.Errorf("interface %s already has pmass entity id %s", n.id, n.pmaasEntityId))
	}

	n.pmaasEntityId = pmaasEntityId
}

func (n *NetInterface) HostPmaasEntityId() string {
	return n.hostPmaasEntityId
}

func (n *NetInterface) SetHostPmaasEntityId(pmaasEntityId string) {
	if n.hostPmaasEntityId != "" {
		panic(fmt.Errorf("interface %s already has host pmass entity id %s", n.id, n.hostPmaasEntityId))
	}

	n.hostPmaasEntityId = pmaasEntityId
}

func (n *NetInterface) GetStub(container spi.IPMAASContainer) entities.NetworkInterface {
	if n.stub == nil {
		n.stub = newNetInterfaceStub(
			n.log,
			n.id,
			&spicommon.ThreadSafeEntityWrapper[entities.NetworkInterface]{
				Container: container,
				Entity:    n,
			})
	}

	return n.stub
}

func (n *NetInterface) CloseStubIfPresent() {
	if n.stub != nil {
		n.stub.close()
		n.stub = nil
	}
}

// Update integrates a new poll sample into the interface state and triggers relevant events.
// This function must only be called when we have new data.  That way unsuccessful poll attempts will not
// update the LastUpdateTime, and the next successful poll will correctly account for the down period.
func (n *NetInterface) Update(
	hostData *common.HostData,
	ifData *common.IfData,
	hostEvent *netmonevents.HostEvent,
	events *[]any) {
	hostInterfaceEvent := netmonevents.HostInterfaceEvent{
		HostEvent:    *hostEvent,
		NetInterface: n.pmaasEntityId,
	}

	now := time.Now()
	previousTime := n.data.LastUpdateTime

	if previousTime.IsZero() {
		previousTime = n.baselineTime
	}

	n.data.LastUpdateTime = now

	if ifData.Index != 0 {
		n.data.Index = uint32(ifData.Index)
	}

	if ifData.PhysAddress != "" {
		n.data.PhysAddress = ifData.PhysAddress
	}

	n.data.HostUptimeSeconds = hostData.UptimeSeconds
	n.data.Speed = uint64(ifData.Speed)

	n.updateStatus(ifData, &hostInterfaceEvent, events)
	n.updateIpAddresses(ifData, &hostInterfaceEvent, events)
	n.updateTrafficStats(previousTime, ifData, &hostInterfaceEvent, events)
	n.updateErrorStats(ifData, &hostInterfaceEvent, events)
	n.updateDiscardStats(ifData, &hostInterfaceEvent, events)
}

func (n *NetInterface) updateStatus(ifData *common.IfData, hostInterfaceEvent *netmonevents.HostInterfaceEvent, events *[]any) {
	currentStatus := n.data.Status
	newStatus := describeStatus(ifData.OperStatus)

	if newStatus != currentStatus {
		event := netmonevents.HostInterfaceStatusChangeEvent{
			HostInterfaceEvent: *hostInterfaceEvent,
			OldValue:           currentStatus,
			NewValue:           newStatus,
		}
		*events = append(*events, event)
	}
	n.data.Status = newStatus
}

func (n *NetInterface) updateIpAddresses(ifData *common.IfData, hostInterfaceEvent *netmonevents.HostInterfaceEvent, events *[]any) {
	// Sort the addresses to ensure the slice equality check works consistently
	// and that the addresses display consistently.
	slices.SortFunc(ifData.IpAddresses, IpAddressSortFunc)

	currentIpv4Addresses := n.data.IpV4Addresses
	newIpv4Addresses := commonslices.Apply(
		filter(ifData.IpAddresses, func(entry *common.IpMapEntry) bool { return entry.IpVersion == 4 }),
		func(entry *common.IpMapEntry) string { return entry.Address.String() })

	if len(newIpv4Addresses) > 0 && !slices.Equal(currentIpv4Addresses, newIpv4Addresses) {
		n.data.IpV4Addresses = newIpv4Addresses
		n.data.LastIpV4AddressChangeTime = time.Now()
	}

	currentIpAddresses := n.data.IpAddresses

	if len(ifData.IpAddresses) > 0 &&
		!slices.EqualFunc(
			currentIpAddresses,
			ifData.IpAddresses,
			func(a net.IP, b common.IpMapEntry) bool { return a.Equal(b.Address) }) {
		newAddresses := commonslices.Apply(
			ifData.IpAddresses,
			func(entry *common.IpMapEntry) net.IP { return entry.Address })
		event := netmonevents.HostInterfaceAddressChangeEvent{
			HostInterfaceEvent: *hostInterfaceEvent,
			OldValue:           currentIpAddresses,
			NewValue:           newAddresses,
		}
		*events = append(*events, event)
		n.data.IpAddresses = newAddresses
		n.data.LastIpAddressesChangeTime = time.Now()
	}
}

// IpAddressSortFunc orders addresses by IP version, then by address. The address list of an interface is kept in this
// order so that two lists of the same addresses compare equal.
func IpAddressSortFunc(a, b common.IpMapEntry) int {
	if a.IpVersion != b.IpVersion {
		return cmp.Compare(a.IpVersion, b.IpVersion)
	}

	return bytes.Compare(normalizeIp(a.Address), normalizeIp(b.Address))
}

// normalizeIp gives an address the same bytes however it was written, so that an IPv4 address held as 4 bytes sorts the
// same as one held as 16.
func normalizeIp(ip net.IP) []byte {
	if v4 := ip.To4(); v4 != nil {
		return v4
	}

	return ip.To16()
}

// sortIps puts addresses in the order IpAddressSortFunc gives the entries they came from.
func sortIps(ips []net.IP) {
	version := func(ip net.IP) int32 {
		if ip.To4() != nil {
			return 4
		}

		return 6
	}

	slices.SortFunc(ips, func(a, b net.IP) int {
		return IpAddressSortFunc(common.IpMapEntry{IpVersion: version(a), Address: a}, common.IpMapEntry{IpVersion: version(b), Address: b})
	})
}

func describeStatus(operStatus int32) string {
	switch operStatus {
	case 1:
		return "Up"
	case 2:
		return "Down"
	default:
		return "Unknown"
	}
}

func (n *NetInterface) updateTrafficStats(
	previousTime time.Time,
	ifData *common.IfData,
	hostInterfaceEvent *netmonevents.HostInterfaceEvent,
	events *[]any) {
	if ifData.HasHighCapacityCounters() {
		n.highCapacity = true
	} else if n.highCapacity {
		n.log.Warn("the poll has no 64-bit counters, which the device has had: its traffic was not counted", "interface", n.id)

		return
	}

	currentBytesIn := n.data.BytesIn
	currentBytesOut := n.data.BytesOut
	currentPacketsIn := n.data.PacketsIn
	currentPacketsOut := n.data.PacketsOut
	newBytesIn := ifData.GetInOctets()
	newBytesOut := ifData.GetOutOctets()
	newPacketsIn := ifData.GetAllInPackets()
	newPacketsOut := ifData.GetAllOutPackets()

	if !previousTime.IsZero() {
		previous := traffic.Sample{Time: previousTime, BytesIn: currentBytesIn, BytesOut: currentBytesOut}
		current := traffic.Sample{
			Time:              n.data.LastUpdateTime,
			HostUptimeSeconds: n.data.HostUptimeSeconds,
			BytesIn:           newBytesIn,
			BytesOut:          newBytesOut,
			MaxIn:             ifData.GetInOctetsMaxValue(),
			MaxOut:            ifData.GetOutOctetsMaxValue(),
			SpeedBps:          n.data.Speed,
		}
		elapsed := current.Time.Sub(previous.Time)
		delta := traffic.Between(previous, current)

		recordRate(&n.data, elapsed, delta)

		if delta.Valid {
			n.updateDailyTotals(n.data.LastUpdateTime, uint64(elapsed/time.Second), delta.BytesIn, delta.BytesOut)
		}
	}

	if currentBytesIn != newBytesIn ||
		currentBytesOut != newBytesOut ||
		currentPacketsIn != newPacketsIn ||
		currentPacketsOut != newPacketsOut {
		event := netmonevents.HostInterfaceTrafficStatsChangeEvent{
			HostInterfaceEvent: *hostInterfaceEvent,
			OldBytesIn:         currentBytesIn,
			NewBytesIn:         newBytesIn,
			OldBytesOut:        currentBytesOut,
			NewBytesOut:        newBytesOut,
			OldPacketsIn:       currentPacketsIn,
			NewPacketsIn:       newPacketsIn,
			OldPacketsOut:      currentPacketsOut,
			NewPacketsOut:      newPacketsOut,
		}
		*events = append(*events, event)
		n.data.BytesIn = newBytesIn
		n.data.BytesOut = newBytesOut
		n.data.PacketsIn = newPacketsIn
		n.data.PacketsOut = newPacketsOut
	}
}

// daySegment is the part of an interval's traffic that fell on one calendar day.
type daySegment struct {
	dayStart time.Time
	in       uint64
	out      uint64
}

// splitAcrossDays divides the traffic of an interval that ends at `end` and lasted elapsedSeconds between the calendar
// days it covers, assuming the traffic was steady over the interval. Days are in the time zone of `end`.
func splitAcrossDays(end time.Time, elapsedSeconds uint64, deltaBytesIn uint64, deltaBytesOut uint64) []daySegment {
	if elapsedSeconds == 0 {
		return nil
	}

	bytesInPerSec := float64(deltaBytesIn) / float64(elapsedSeconds)
	bytesOutPerSec := float64(deltaBytesOut) / float64(elapsedSeconds)

	var segments []daySegment

	for curr := end.Add(-time.Duration(elapsedSeconds) * time.Second); ; {
		dayStart := time.Date(curr.Year(), curr.Month(), curr.Day(), 0, 0, 0, 0, curr.Location())
		nextDay := time.Date(curr.Year(), curr.Month(), curr.Day()+1, 0, 0, 0, 0, curr.Location())

		if nextDay.After(end) {
			// The interval ends before the next midnight, so the rest of it falls within this day.
			duration := end.Sub(curr).Seconds()
			segments = append(segments, daySegment{dayStart, uint64(bytesInPerSec * duration), uint64(bytesOutPerSec * duration)})

			return segments
		}

		// The interval crosses midnight: take the part up to it, and go on from there.
		duration := nextDay.Sub(curr).Seconds()
		segments = append(segments, daySegment{dayStart, uint64(bytesInPerSec * duration), uint64(bytesOutPerSec * duration)})
		curr = nextDay
	}
}

// updateDailyTotals tracks the total incoming and outgoing bytes on a daily basis.
// It uses linear interpolation to accurately distribute the traffic across days
// if the given time interval crosses one or more midnight boundaries.
func (n *NetInterface) updateDailyTotals(now time.Time, elapsedSeconds uint64, deltaBytesIn uint64, deltaBytesOut uint64) {
	for i, segment := range splitAcrossDays(now, elapsedSeconds, deltaBytesIn, deltaBytesOut) {
		if i > 0 {
			// Move the ring buffer to the next day and reset the new day's counters
			n.data.CurrentDayIndex = stepDailyHistoryIndex(n.data.CurrentDayIndex)
			n.data.DailyBytesIn[n.data.CurrentDayIndex] = 0
			n.data.DailyBytesOut[n.data.CurrentDayIndex] = 0
		}

		n.data.DailyBytesIn[n.data.CurrentDayIndex] += segment.in
		n.data.DailyBytesOut[n.data.CurrentDayIndex] += segment.out
	}
}

func stepDailyHistoryIndex(index uint) uint {
	if index == data.NetInterfaceDailyHistorySize-1 {
		return 0
	}
	return index + 1
}

func (n *NetInterface) updateErrorStats(ifData *common.IfData, hostInterfaceEvent *netmonevents.HostInterfaceEvent, events *[]any) {
	currentErrorsIn := n.data.ErrorsIn
	currentErrorsOut := n.data.ErrorsOut
	newErrorsIn := ifData.GetInErrors()
	newErrorsOut := ifData.GetOutErrors()

	if currentErrorsIn != newErrorsIn ||
		currentErrorsOut != newErrorsOut {
		event := netmonevents.HostInterfaceErrorStatsChangeEvent{
			HostInterfaceEvent: *hostInterfaceEvent,
			OldErrorsIn:        currentErrorsIn,
			NewErrorsIn:        newErrorsIn,
			OldErrorsOut:       currentErrorsOut,
			NewErrorsOut:       newErrorsOut,
		}
		*events = append(*events, event)
		n.data.ErrorsIn = newErrorsIn
		n.data.ErrorsOut = newErrorsOut
	}
}

func (n *NetInterface) updateDiscardStats(ifData *common.IfData, hostInterfaceEvent *netmonevents.HostInterfaceEvent, events *[]any) {
	currentDiscardsIn := n.data.DiscardsIn
	currentDiscardsOut := n.data.DiscardsOut
	newDiscardsIn := ifData.GetInDiscards()
	newDiscardsOut := ifData.GetOutDiscards()

	if currentDiscardsIn != newDiscardsIn ||
		currentDiscardsOut != newDiscardsOut {
		event := netmonevents.HostInterfaceDiscardStatsChangeEvent{
			HostInterfaceEvent: *hostInterfaceEvent,
			OldDiscardsIn:      currentDiscardsIn,
			NewDiscardsIn:      newDiscardsIn,
			OldDiscardsOut:     currentDiscardsOut,
			NewDiscardsOut:     newDiscardsOut,
		}
		*events = append(*events, event)
		n.data.DiscardsIn = newDiscardsIn
		n.data.DiscardsOut = newDiscardsOut
	}
}

func (n *NetInterface) RegisterConfiguredListeners(container spi.IPMAASContainer) {
	if len(n.onAddressChangeListeners) == 0 {
		return
	}

	hostPmaasEntityId := n.hostPmaasEntityId
	interfacePmaasEntityId := n.pmaasEntityId

	predicate := func(info *events.EventInfo) bool {
		if info.SourceEntityId != hostPmaasEntityId {
			return false
		}

		event, ok := info.Event.(netmonevents.HostInterfaceAddressChangeEvent)

		if !ok {
			return false
		}

		return event.NetInterface == interfacePmaasEntityId
	}

	receiver := func(info *events.EventInfo) error {
		e := info.Event.(netmonevents.HostInterfaceAddressChangeEvent)
		invocations := make([]func(), len(n.onAddressChangeListeners))
		for i, listener := range n.onAddressChangeListeners {
			invocations[i] = func() {
				listener(e)
			}
		}

		err := container.EnqueueOnServerGoRoutine(invocations)

		if err != nil {
			return fmt.Errorf("error enqueuing HostInterfaceAddressChangeEvent listener invocation: %w\n", err)
		}

		return nil
	}

	handle, err := container.RegisterEventReceiver(predicate, receiver)

	if err != nil {
		panic(fmt.Errorf("failed to register event receiver for interface %s: %w", n.id, err))
	}

	n.onAddressChangeListenersEventReceiverHandle = handle
}

func (n *NetInterface) DeregisterConfiguredListeners(container spi.IPMAASContainer) {
	if n.onAddressChangeListenersEventReceiverHandle == 0 {
		return
	}

	err := container.DeregisterEventReceiver(n.onAddressChangeListenersEventReceiverHandle)

	if err == nil {
		n.onAddressChangeListenersEventReceiverHandle = 0
	} else {
		n.log.Error("error deregistering receiver for HostInterfaceAddressChangeEvent", "interface", n.id, "error", err)
	}
}

func filter[S any](inputs []S, predicate func(entry *S) bool) []S {
	results := make([]S, 0, len(inputs))

	for i := 0; i < len(inputs); i++ {
		if predicate(&inputs[i]) {
			results = append(results, inputs[i])
		}
	}

	return results
}

// maxIntervalsPerSlot is how many scan intervals one sample may span before its rate is not recorded. A sample that
// follows a longer gap says how much moved over the whole gap, not how fast.
const maxIntervalsPerSlot = 2

// recordRate puts the rate over the time since the previous sample into the rate histories, one slot per scan interval.
// A gap in the data takes a slot for each interval it spans, all of them empty, so that the graph shows the gap where it
// was. A sample whose traffic cannot be compared with the previous one, or that follows a gap, has no rate either.
func recordRate(d *data.NetInterfaceData, elapsed time.Duration, delta traffic.Delta) {
	interval := time.Duration(common.ScanIntervalSeconds) * time.Second
	intervals := int(max(1, (elapsed+interval/2)/interval))

	if intervals > maxIntervalsPerSlot || !delta.Valid {
		for range min(intervals, data.NetInterfaceDataHistorySize) {
			d.CurrentHistoryIndex = stepHistoryIndex(d.CurrentHistoryIndex)
			d.BytesInRateHistory[d.CurrentHistoryIndex] = 0
			d.BytesOutRateHistory[d.CurrentHistoryIndex] = 0
			d.SetRateKnown(d.CurrentHistoryIndex, false)
		}

		return
	}

	d.CurrentHistoryIndex = stepHistoryIndex(d.CurrentHistoryIndex)

	seconds := uint64(elapsed / time.Second)

	if seconds == 0 {
		seconds = 1
	}

	d.BytesInRateHistory[d.CurrentHistoryIndex] = delta.BytesIn / seconds
	d.BytesOutRateHistory[d.CurrentHistoryIndex] = delta.BytesOut / seconds
	d.SetRateKnown(d.CurrentHistoryIndex, true)
}

func stepHistoryIndex(index uint) uint {
	if index == data.NetInterfaceDataHistorySize-1 {
		return 0
	}

	return index + 1
}
