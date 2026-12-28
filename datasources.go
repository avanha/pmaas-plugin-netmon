package netmon

import (
	"context"
	"time"

	"github.com/avanha/pmaas-plugin-netmon/data"
	"github.com/avanha/pmaas-plugin-netmon/entities"
	"github.com/avanha/pmaas-plugin-netmon/internal/host"
	"github.com/avanha/pmaas-spi"
	"github.com/avanha/pmaas-spi/datasource"
	"github.com/avanha/pmaas-spi/timeline"
	"github.com/avanha/pmaas-spi/tracking"
)

// The states of the reachability strip, as the page reads them. A host whose reachability was not known, or that was not heard from,
// is a stretch of no data.
const (
	stateUp   = 0
	stateDown = 1
)

// pollsHeld is how many polls a row's reachability is taken to hold. A host is polled every interval and a row is stored for each
// poll, so a row's state holds a little over one interval: more than that with no row is a time the server was not running.
const pollsHeld = 3

// pingSpecs are the columns of the ping source. A round trip time of zero is a ping that got no reply, not a fast one, so it is a gap.
// A bucket has the average of the average, the lowest of the lowest and the highest of the highest.
var pingSpecs = []datasource.Spec{
	{Field: "PingRttAverage", Name: "rtt_average", Unit: "ms", Scale: 1e-6, ZeroIsGap: true},
	{Field: "PingRttMin", Name: "rtt_min", Unit: "ms", Scale: 1e-6, ZeroIsGap: true, Aggregate: tracking.AggregateMin},
	{Field: "PingRttMax", Name: "rtt_max", Unit: "ms", Scale: 1e-6, ZeroIsGap: true, Aggregate: tracking.AggregateMax},
	{Field: "PingPacketLoss", Name: "packet_loss", Unit: "%"},
}

// registerDataSources registers the data sources of the entities of this plugin, by the type they were registered with.
func (p *plugin) registerDataSources() {
	p.container.RegisterEntityDataSource(entities.HostType, entities.CurrentSource, p.currentDataSource)
	p.container.RegisterEntityDataSource(entities.HostType, entities.PingSource, p.pingDataSource)
	p.container.RegisterEntityDataSource(entities.HostType, entities.StateSource, p.stateDataSource)
	p.container.RegisterEntityDataSource(entities.NetworkInterfaceType, entities.TrafficSource, p.trafficDataSource)
	p.container.RegisterEntityDataSource(entities.NetworkInterfaceType, entities.InterfaceDailySource, p.interfaceDailyDataSource)
	p.container.RegisterEntityDataSource(entities.NetworkInterfaceType, entities.IpChangesSource, p.ipChangesDataSource)
	p.container.RegisterEntityDataSource(entities.NetworkInterfaceType, entities.InterfaceTotalsSource, p.interfaceTotalsDataSource)
}

// findHost finds the host with the PMAAS id. It runs on the plugin goroutine, which owns the hosts.
func (p *plugin) findHost(pmaasEntityId string) (*host.Host, bool) {
	for _, hostInstance := range p.hosts {
		if hostInstance.PmaasEntityId() == pmaasEntityId {
			return hostInstance, true
		}
	}

	return nil, false
}

// stopping is whether the plugin has stopped or is not yet started: a query started then could not be waited for.
func (p *plugin) stopping() bool {
	return p.ctx == nil || p.ctx.Err() != nil
}

// startQuery runs a query on a goroutine of its own, which the plugin waits for when it stops (see spi.StartDataQuery). It runs on
// the plugin goroutine. The query ends when the request does, and when the plugin stops.
func (p *plugin) startQuery(
	request spi.DataRequest, run func(ctx context.Context) (spi.DataResponse, error)) <-chan spi.DataResult {
	ctx, cancel := context.WithCancel(request.Context)
	stop := context.AfterFunc(p.ctx, cancel)

	return spi.StartDataQuery(ctx, &p.monitors, func(ctx context.Context) (spi.DataResponse, error) {
		defer cancel()
		defer stop()

		return run(ctx)
	})
}

// startHostQuery finds the host and its repo, and starts a query on them.
func (p *plugin) startHostQuery(
	entityId string, request spi.DataRequest,
	run func(ctx context.Context, hostInstance *host.Host, repo tracking.TrackableHistoryRepo) (spi.DataResponse, error)) <-chan spi.DataResult {
	hostInstance, found := p.findHost(entityId)

	if !found || p.stopping() {
		return datasource.Failed(spi.ErrDataNotFound)
	}

	repo := hostInstance.HistoryRepo()

	return p.startQuery(request, func(ctx context.Context) (spi.DataResponse, error) {
		return run(ctx, hostInstance, repo)
	})
}

// currentDataSource answers with the live state of the host. It needs no query: it reads the host on the plugin goroutine, which
// owns it, so it is as fresh as the host is.
func (p *plugin) currentDataSource(entityId string, request spi.DataRequest) <-chan spi.DataResult {
	hostInstance, found := p.findHost(entityId)

	if !found || p.stopping() {
		return datasource.Failed(spi.ErrDataNotFound)
	}

	return datasource.Completed(currentResponse(hostInstance.HostData(), request.To))
}

// currentResponse is the response of the current source for the state of a host. A host that has not been polled yet has none. A
// time that has never been set has no column.
func currentResponse(state data.HostData, at time.Time) spi.DataResponse {
	if state.LastUpdateTime.IsZero() {
		return spi.DataResponse{}
	}

	values := []datasource.Scalar{
		{Name: "reachability", Value: float64(state.Reachability)},
		{Name: "update_time", Unit: "s", Value: datasource.EpochSeconds(state.LastUpdateTime)},
		{Name: "uptime_seconds", Unit: "s", Value: float64(state.UptimeSeconds)},
		{Name: "packet_loss", Unit: "%", Value: state.PingPacketLoss},
		{Name: "unreachable_count", Value: float64(state.UnreachableStartCount)},
	}

	// A round trip time of zero is no reply.
	if state.PingRttAverage > 0 {
		values = append(values,
			datasource.Scalar{Name: "rtt_average", Unit: "ms", Value: milliseconds(state.PingRttAverage)},
			datasource.Scalar{Name: "rtt_min", Unit: "ms", Value: milliseconds(state.PingRttMin)},
			datasource.Scalar{Name: "rtt_max", Unit: "ms", Value: milliseconds(state.PingRttMax)},
			datasource.Scalar{Name: "rtt_stddev", Unit: "ms", Value: milliseconds(state.PingRttStdDev)})
	}

	for _, marker := range []struct {
		name string
		at   time.Time
	}{
		{"reachability_since", state.LastReachabilityChangeTime},
		{"last_unreachable_time", state.LastUnreachableStartTime},
		{"last_partial_loss_time", state.LastPingPartialPacketLossTime},
	} {
		if !marker.at.IsZero() {
			values = append(values, datasource.Scalar{Name: marker.name, Unit: "s", Value: datasource.EpochSeconds(marker.at)})
		}
	}

	return datasource.RowResponse(at, values)
}

func milliseconds(d time.Duration) float64 {
	return float64(d) / float64(time.Millisecond)
}

func (p *plugin) pingDataSource(entityId string, request spi.DataRequest) <-chan spi.DataResult {
	return p.startHostQuery(entityId, request, func(ctx context.Context, _ *host.Host, repo tracking.TrackableHistoryRepo) (spi.DataResponse, error) {
		return datasource.Query(ctx, repo, request, pingSpecs)
	})
}

func (p *plugin) stateDataSource(entityId string, request spi.DataRequest) <-chan spi.DataResult {
	return p.startHostQuery(entityId, request, func(ctx context.Context, hostInstance *host.Host, repo tracking.TrackableHistoryRepo) (spi.DataResponse, error) {
		hold := time.Duration(hostInstance.TrackingConfig().PollIntervalSeconds) * time.Second * pollsHeld

		return queryState(ctx, repo, request, time.Now(), hold)
	})
}

// queryState is a row for each stretch of the range in which the host was reachable or not, with its start and end and its state. A
// stretch in which it is not known is a row with no state: before the first reachability the history has, and while nothing was
// heard of the host for longer than a row holds, which is the server not running.
func queryState(
	ctx context.Context, repo tracking.TrackableHistoryRepo, request spi.DataRequest, now time.Time, hold time.Duration) (spi.DataResponse, error) {
	segments, err := timeline.Build(ctx, repo, request.From, request.To, now, reachabilityTimeline(hold))

	return timeline.Response(segments, err)
}

// reachabilityTimeline is what a timeline of the reachability of a host is made from.
func reachabilityTimeline(hold time.Duration) timeline.Config {
	return timeline.Config{Field: "Reachability", RowField: "Reachability", Hold: hold, StateOf: reachabilityState}
}

// reachabilityState is the state of a stored reachability. A reachability that is not known is no data.
func reachabilityState(value any) (int, bool) {
	number, ok := datasource.Float(value)

	if !ok {
		return 0, false
	}

	switch int(number) {
	case data.ReachabilityReachable:
		return stateUp, true
	case data.ReachabilityUnreachable:
		return stateDown, true
	default:
		return timeline.NoData, true
	}
}
