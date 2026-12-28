package host

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"log/slog"
	"maps"
	"time"

	"github.com/avanha/pmaas-plugin-netmon/config"
	"github.com/avanha/pmaas-plugin-netmon/data"
	"github.com/avanha/pmaas-plugin-netmon/entities"
	netmonevents "github.com/avanha/pmaas-plugin-netmon/events"
	"github.com/avanha/pmaas-plugin-netmon/internal/common"
	"github.com/avanha/pmaas-plugin-netmon/internal/netinterface"
	spi "github.com/avanha/pmaas-spi"
	"github.com/avanha/pmaas-spi/alert"
	spicommon "github.com/avanha/pmaas-spi/common"
	spievents "github.com/avanha/pmaas-spi/events"
	"github.com/avanha/pmaas-spi/tracking"
)

type Host struct {
	log                 *slog.Logger
	id                  string
	config              config.Host
	netInterfaces       map[string]*netinterface.NetInterface
	pmassEntityId       string
	trackingConfig      tracking.Config
	container           spi.IPMAASContainer
	trackingHistoryRepo tracking.TrackableHistoryRepo
	restore             tracking.RestoreCoordinator
	data                data.HostData
	stub                *stub
}

func NewHost(log *slog.Logger, id string, config config.Host, trackingConfig tracking.Config, container spi.IPMAASContainer) *Host {
	return &Host{
		log:            log,
		id:             id,
		config:         config,
		trackingConfig: trackingConfig,
		container:      container,
		netInterfaces:  make(map[string]*netinterface.NetInterface),
		data: data.HostData{
			Name:      config.Name,
			IpAddress: config.IpAddress,
		},
	}
}

func (h *Host) Id() string {
	return h.id
}

func (h *Host) Name() string {
	return h.config.Name
}

func (h *Host) IpAddress() string {
	return h.config.IpAddress
}

func (h *Host) NetInterfaces() iter.Seq2[string, *netinterface.NetInterface] {
	return maps.All(h.netInterfaces)
}

func (h *Host) PmaasEntityId() string {
	return h.pmassEntityId
}

func (h *Host) PingEnabled() bool {
	return h.config.PingEnabled
}

func (h *Host) PingUseIcmp() bool {
	return h.config.PingUseIcmp
}

func (h *Host) PingCount() int {
	return h.config.PingCount
}

func (h *Host) PingTimeoutSeconds() int {
	return h.config.PingTimeoutSeconds
}

func (h *Host) SnmpEnabled() bool {
	return h.config.SnmpEnabled
}

// Prober is what says whether the host is reachable in place of pinging it, or nil to ping it.
func (h *Host) Prober() config.Prober {
	return h.config.Prober
}

// UnreachableAlert is how long the host has to be unreachable before an alert is raised, and how severe it is, or false if
// there is to be none.
func (h *Host) UnreachableAlert() (time.Duration, alert.SeverityFunc, bool) {
	return h.config.UnreachableAlert()
}

func (h *Host) TrackingConfig() tracking.Config {
	return h.trackingConfig
}

func (h *Host) Data() tracking.DataSample {
	return tracking.DataSample{
		LastUpdateTime: h.data.LastUpdateTime,
		Data:           h.data,
	}
}

// ExpectHistory is called when the host is registered, if the server has a history provider. Live tracking then waits,
// for a limited time, for the history repo to arrive and the restore to finish, however soon the first scan comes.
func (h *Host) ExpectHistory() {
	h.restore.Expect()
}

// SetHistoryRepo is called on the plugin goroutine when the history repo arrives or is taken away. The first repo starts
// a restore of the host's state, unless live tracking has already begun.
func (h *Host) SetHistoryRepo(trackingHistoryRepo tracking.TrackableHistoryRepo) error {
	h.trackingHistoryRepo = trackingHistoryRepo

	if trackingHistoryRepo == nil {
		h.restore.Cancel()
		return nil
	}

	gate, ok := h.restore.Begin()

	if !ok {
		h.log.Debug("not restoring state from history", "host", h.id)
		return nil
	}

	go h.loadStateFromHistory(trackingHistoryRepo, gate)

	return nil
}

// HistoryRepo is the repo of the host's history, or nil if it has none. It runs on the plugin goroutine.
func (h *Host) HistoryRepo() tracking.TrackableHistoryRepo {
	return h.trackingHistoryRepo
}

func (h *Host) ClearPmaasEntityId() {
	h.pmassEntityId = ""
}

func (h *Host) SetPmaasEntityId(pmassEntityId string) {
	if h.pmassEntityId != "" {
		panic(fmt.Errorf("host %s already has pmass entity id %s", h.id, h.pmassEntityId))
	}

	h.pmassEntityId = pmassEntityId
}

func (h *Host) GetStub(container spi.IPMAASContainer) entities.Host {
	if h.stub == nil {
		h.stub = newHostStub(
			h.log,
			h.id,
			&spicommon.ThreadSafeEntityWrapper[entities.Host]{
				Container: container,
				Entity:    h,
			})
	}

	return h.stub
}

func (h *Host) CloseStubIfPresent() {
	if h.stub != nil {
		h.stub.close()
		h.stub = nil
	}
}

func (h *Host) AddNetInterface(key string, netInterface *netinterface.NetInterface) {
	h.netInterfaces[key] = netInterface
}

func (h *Host) Update(newData *common.HostData, events *[]any) {
	h.data.LastUpdateTime = newData.LastUpdateTime

	hostEvent := netmonevents.HostEvent{
		EntityEvent: spievents.EntityEvent{
			Id:         h.pmassEntityId,
			EntityType: entities.HostType,
			Name:       h.Name(),
		},
	}

	pingReachability := data.ReachabilityUnknown
	snmpReachability := data.ReachabilityUnknown

	if h.PingEnabled() && newData.PingPacketsSent > 0 {
		pingReachability = h.updatePingData(newData, &hostEvent, events)
	}

	if h.SnmpEnabled() {
		snmpReachability = h.updateSnmpData(newData, &hostEvent, events)
	}

	newReachability := calcReachability(pingReachability, snmpReachability)

	if h.data.Reachability != newReachability {
		if newReachability == data.ReachabilityUnreachable {
			h.data.UnreachableStartCount = h.data.UnreachableStartCount + 1
			h.data.LastUnreachableStartTime = newData.LastUpdateTime
		}

		*events = append(*events, netmonevents.HostReachabilityChangeEvent{
			HostEvent: hostEvent,
			OldValue:  h.data.Reachability,
			NewValue:  newReachability,
		})
		h.data.Reachability = newReachability
		h.data.LastReachabilityChangeTime = newData.LastUpdateTime
	}
}

func (h *Host) updatePingData(newData *common.HostData, hostEvent *netmonevents.HostEvent, events *[]any) int {
	h.data.PingStatus = newData.PingStatus
	h.data.PingPacketsSent = newData.PingPacketsSent

	if newData.PingPacketLoss == 100.0 && h.data.PingPacketLoss < 100.0 {
		h.data.PingUnreachableStartCount = h.data.PingUnreachableStartCount + 1
		h.data.LastPingUnreachableStartTime = newData.LastUpdateTime
	} else if newData.PingPacketLoss < 100.0 && h.data.PingPacketLoss == 100.0 {
		h.data.LastPingReachableStartTime = newData.LastUpdateTime
	}

	if newData.PingPacketLoss > 0.0 && newData.PingPacketLoss < 100.0 {
		h.data.LastPingPartialPacketLossTime = newData.LastUpdateTime
	}

	if h.data.PingPacketLoss != newData.PingPacketLoss {
		*events = append(*events, netmonevents.HostPingPacketLossChangeEvent{
			HostEvent: *hostEvent,
			OldValue:  h.data.PingPacketLoss,
			NewValue:  newData.PingPacketLoss,
		})
		h.data.PingPacketLoss = newData.PingPacketLoss
	}

	h.data.PingRttAverage = newData.PingRttAvg
	h.data.PingRttMin = newData.PingRttMin
	h.data.PingRttMax = newData.PingRttMax
	h.data.PingRttStdDev = newData.PingRttStdDev

	if newData.PingPacketLoss == 100.0 {
		return data.ReachabilityUnreachable
	}

	return data.ReachabilityReachable
}

func (h *Host) updateSnmpData(newData *common.HostData, hostEvent *netmonevents.HostEvent, events *[]any) int {
	h.data.SnmpStatus = newData.SnmpStatus

	if newData.UptimeSeconds != 0 && h.data.UptimeSeconds != newData.UptimeSeconds {
		*events = append(*events, netmonevents.HostUptimeChangeEvent{
			HostEvent: *hostEvent,
			OldValue:  h.data.UptimeSeconds,
			NewValue:  newData.UptimeSeconds,
		})
		h.data.UptimeSeconds = newData.UptimeSeconds
	}

	for _, ifData := range newData.IfDataList {
		h.updateInterface(newData, &ifData, hostEvent, events)
	}

	if newData.SnmpSuccess {
		return data.ReachabilityReachable
	}

	return data.ReachabilityUnreachable
}

func calcReachability(pingReachability, snmpReachability int) int {
	if pingReachability == data.ReachabilityReachable || snmpReachability == data.ReachabilityReachable {
		return data.ReachabilityReachable
	}

	if pingReachability == data.ReachabilityUnknown && snmpReachability == data.ReachabilityUnknown {
		return data.ReachabilityUnknown
	}

	// None were reachable, and at least one status was known to be unreachable, so unreachable it is
	return data.ReachabilityUnreachable
}

// HostData is the state of the host, with its PMAAS id.
func (h *Host) HostData() data.HostData {
	state := h.data
	state.PmaasEntityId = h.pmassEntityId

	return state
}

func (h *Host) updateInterface(hostData *common.HostData, ifData *common.IfData, hostEvent *netmonevents.HostEvent, events *[]any) {
	interfaceInstance := h.findInterface(ifData)

	if interfaceInstance == nil {
		return
	}

	interfaceInstance.Update(hostData, ifData, hostEvent, events)
}

type interfaceIdStrategy func(ifData *common.IfData) (string, string)

var interfaceIdStrategies = []interfaceIdStrategy{
	func(ifData *common.IfData) (string, string) {
		if ifData.Name == "" {
			return "name", ""
		}

		return "name", config.GetInterfaceNameKey(ifData.Name)
	},
	func(ifData *common.IfData) (string, string) {
		if ifData.PhysAddress == "" {
			return "physAddress", ""
		}

		return "physAddress", config.GetInterfacePhysAddressKey(ifData.PhysAddress)
	},
	func(ifData *common.IfData) (string, string) {
		return "ifIndex", config.GetInterfaceIndexKey(ifData.Index)
	},
}

func (h *Host) findInterface(ifData *common.IfData) *netinterface.NetInterface {
	for _, strategy := range interfaceIdStrategies {
		_, key := strategy(ifData)

		if key == "" {
			//fmt.Printf("%T findInterface strategy %s not applicable\n", p, strategyName)
			continue
		}

		iface := h.findInterfaceByKey(key)

		if iface == nil {
			//fmt.Printf("%T findInterface by %s failed\n", p, key)
		} else {
			h.log.Debug("found interface", "host", h.config.Name, "key", key)
			return iface
		}
	}

	return nil
}

func (h *Host) findInterfaceByKey(key string) *netinterface.NetInterface {
	iface, ok := h.netInterfaces[key]

	if ok {
		return iface
	}

	return nil
}

// loadStateFromHistory reads the host's last state and applies it on the plugin goroutine. It runs on its own goroutine,
// and always opens the gate when it is done, whether the restore worked or not.
func (h *Host) loadStateFromHistory(historyRepo tracking.TrackableHistoryRepo, gate *tracking.RestoreGate) {
	// Marked as a restore, so that the history provider limits how many run at once.
	ctx, cancel := context.WithTimeout(tracking.WithRestore(context.Background()), common.RestoreTimeout)
	defer cancel()

	restored, err := h.readState(ctx, historyRepo)

	if err != nil {
		if errors.Is(err, tracking.ErrNoData) {
			h.log.Info("no history to restore host state from", "host", h.id)
		} else {
			h.log.Warn("unable to restore host state from history", "host", h.id, "error", err)
		}

		gate.Open()
		return
	}

	err = h.container.EnqueueOnPluginGoRoutine(func() {
		defer gate.Open()

		if h.restore.Abandoned() {
			h.log.Warn("discarding host state restored too late", "host", h.id)
			return
		}

		h.initFromSample(restored)
		h.log.Info("restored host state from history", "host", h.id, "reachability", restored.Reachability)
	})

	if err != nil {
		h.log.Error("unable to apply restored host state", "host", h.id, "error", err)
		gate.Open()
	}
}

// readState reads the host's most recent sample, and fills in the reachability markers from the history of the
// reachability field when the stored rows have none, which is the case for rows written before the markers were stored.
func (h *Host) readState(ctx context.Context, historyRepo tracking.TrackableHistoryRepo) (data.HostData, error) {
	now := time.Now()
	result := historyRepo.SampleAsOf(ctx, now)

	if result.Error != nil {
		return data.HostData{}, result.Error
	}

	restored, ok := result.Result.Data.(data.HostData)

	if !ok {
		return data.HostData{}, fmt.Errorf("unexpected sample type %T", result.Result.Data)
	}

	if restored.LastReachabilityChangeTime.IsZero() {
		transitions := historyRepo.Transitions(ctx, tracking.TransitionsQuery{
			From:  now.Add(-common.MarkerLookback),
			To:    now,
			Field: "Reachability",
		})

		if transitions.Error == nil {
			applyReachabilityTransitions(&restored, transitions.Result)
		} else {
			h.log.Debug("unable to read reachability history", "host", h.id, "error", transitions.Error)
		}
	}

	return restored, nil
}

// applyReachabilityTransitions sets the reachability markers from the times the reachability changed.
func applyReachabilityTransitions(restored *data.HostData, transitions tracking.Transitions) {
	for _, transition := range transitions.Items {
		restored.LastReachabilityChangeTime = transition.Time

		if value, ok := transition.Value.(int64); ok && value == data.ReachabilityUnreachable {
			restored.LastUnreachableStartTime = transition.Time
		}
	}
}

// initFromSample takes the persistent parts of a restored sample into the host's data. The rest of the host's data
// (its name, its address, the status text, the interface list, and the counts that are since the process started) is
// not stored, and is left as it is. The update time is not restored either: it is when this process last polled the
// host, and restoring it would make the host look current before it has been polled.
func (h *Host) initFromSample(restored data.HostData) {
	h.data.UptimeSeconds = restored.UptimeSeconds
	h.data.PingPacketLoss = restored.PingPacketLoss
	h.data.PingRttAverage = restored.PingRttAverage
	h.data.PingRttMin = restored.PingRttMin
	h.data.PingRttMax = restored.PingRttMax
	h.data.PingRttStdDev = restored.PingRttStdDev
	h.data.Reachability = restored.Reachability
	h.data.LastReachabilityChangeTime = restored.LastReachabilityChangeTime
	h.data.LastUnreachableStartTime = restored.LastUnreachableStartTime
	h.data.LastPingUnreachableStartTime = restored.LastPingUnreachableStartTime
	h.data.LastPingReachableStartTime = restored.LastPingReachableStartTime
	h.data.LastPingPartialPacketLossTime = restored.LastPingPartialPacketLossTime
}

// WaitForInitialLoad is called before the host is first updated from a poll. If a restore of the state of the host or
// of any of its interfaces is in progress it blocks until the restore is done, or a time limit passes, in which case that
// restore is abandoned. The limit is for all of them together, not for each. Since it blocks, it must be called from a
// goroutine other than the plugin's.
func (h *Host) WaitForInitialLoad() {
	deadline := time.Now().Add(common.LoadWaitTimeout)

	if !h.restore.StartLive(time.Until(deadline)) {
		h.log.Warn("host state restore did not finish in time, continuing without it", "host", h.id)
	}

	// The interfaces are only added before the monitoring starts, so they can be read from here.
	for _, netInterface := range h.netInterfaces {
		if !netInterface.WaitForInitialLoad(time.Until(deadline)) {
			h.log.Warn("interface state restore did not finish in time, continuing without it",
				"host", h.id, "interface", netInterface.Id())
		}
	}
}
