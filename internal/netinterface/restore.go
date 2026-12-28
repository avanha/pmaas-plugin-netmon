package netinterface

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/avanha/pmaas-plugin-netmon/data"
	"github.com/avanha/pmaas-plugin-netmon/internal/common"
	"github.com/avanha/pmaas-plugin-netmon/internal/traffic"
	"github.com/avanha/pmaas-spi/tracking"
)

// ringWindow is how far back from the last stored sample the restore reads, to fill the rate histories: a little more
// than the 64 scan intervals they hold.
const ringWindow = 70 * time.Minute

// trafficFields are the stored fields the replay of traffic needs.
var trafficFields = []tracking.SeriesField{
	{Field: "BytesIn"}, {Field: "BytesOut"}, {Field: "HostUptimeSeconds"}, {Field: "Speed"},
}

// ExpectHistory is called when the interface is registered, if the server has a history provider. Live tracking then waits,
// for a limited time, for the history repo to arrive and the restore to finish, however soon the first poll comes.
func (n *NetInterface) ExpectHistory() {
	n.restore.Expect()
}

// SetHistoryRepo is called on the plugin goroutine when the history repo arrives or is taken away. The first repo starts
// a restore of the interface's state, unless live tracking has already begun.
func (n *NetInterface) SetHistoryRepo(historyRepo tracking.TrackableHistoryRepo) error {
	n.historyRepo = historyRepo

	if historyRepo == nil {
		n.restore.Cancel()
		return nil
	}

	gate, ok := n.restore.Begin()

	if !ok {
		n.log.Debug("not restoring state from history", "interface", n.id)
		return nil
	}

	go n.loadStateFromHistory(historyRepo, gate)

	return nil
}

// WaitForInitialLoad is called before the interface is first updated from a poll. If a restore of its state is in
// progress it waits for it, up to the timeout, after which the restore is abandoned. Since it blocks, it must be called
// from a goroutine other than the plugin's.
func (n *NetInterface) WaitForInitialLoad(timeout time.Duration) bool {
	return n.restore.StartLive(timeout)
}

// restoredState is the state read from history, ready to be applied on the plugin goroutine.
type restoredState struct {
	last tracking.DataSample
	// ring holds only the rate histories, as replayed from the stored samples.
	ring data.NetInterfaceData
}

func (n *NetInterface) loadStateFromHistory(historyRepo tracking.TrackableHistoryRepo, gate *tracking.RestoreGate) {
	// Marked as a restore, so that the history provider limits how many run at once.
	ctx, cancel := context.WithTimeout(tracking.WithRestore(context.Background()), common.RestoreTimeout)
	defer cancel()

	state, err := readState(ctx, historyRepo, time.Now())

	if err != nil {
		if errors.Is(err, tracking.ErrNoData) {
			n.log.Info("no history to restore interface state from", "interface", n.id)
		} else {
			n.log.Warn("unable to restore interface state from history", "interface", n.id, "error", err)
		}

		gate.Open()
		return
	}

	err = n.container.EnqueueOnPluginGoRoutine(func() {
		defer gate.Open()

		if n.restore.Abandoned() {
			n.log.Warn("discarding interface state restored too late", "interface", n.id)
			return
		}

		n.applyRestored(state)
		n.log.Info("restored interface state from history", "interface", n.id, "sampleTime", n.baselineTime)
		go n.loadMonthTotals(historyRepo, n.baselineTime)
	})

	if err != nil {
		n.log.Error("unable to apply restored interface state", "interface", n.id, "error", err)
		gate.Open()
	}
}

func readState(ctx context.Context, historyRepo tracking.TrackableHistoryRepo, now time.Time) (restoredState, error) {
	result := historyRepo.SampleAsOf(ctx, now)

	if result.Error != nil {
		return restoredState{}, result.Error
	}

	if _, ok := result.Result.Data.(data.NetInterfaceData); !ok {
		return restoredState{}, fmt.Errorf("unexpected sample type %T", result.Result.Data)
	}

	state := restoredState{last: result.Result}

	if state.last.LastUpdateTime.IsZero() {
		return restoredState{}, tracking.ErrNoData
	}

	state.last.Data = fillAddressChangeTimes(ctx, historyRepo, state.last)

	series := historyRepo.Range(ctx, tracking.RangeQuery{
		From:   state.last.LastUpdateTime.Add(-ringWindow),
		To:     state.last.LastUpdateTime,
		Fields: trafficFields,
	})

	if series.Error != nil {
		return restoredState{}, series.Error
	}

	state.ring = replayRates(samplesFromSeries(series.Result))

	return state, nil
}

// fillAddressChangeTimes returns the restored data with the times the addresses last changed filled in, for the rows that
// do not have them. Rows written before the times were stored do not, and without this the interface would say its
// addresses had never changed until they next did. The times are then taken from the history of the address fields: the
// time of the last row that had a different value from the one before. It is best effort, and a failure leaves a time
// unknown, since it must not stop the rest of the state from being restored.
func fillAddressChangeTimes(ctx context.Context, historyRepo tracking.TrackableHistoryRepo, last tracking.DataSample) data.NetInterfaceData {
	stored := last.Data.(data.NetInterfaceData)

	if stored.LastIpV4AddressChangeTime.IsZero() {
		stored.LastIpV4AddressChangeTime = lastChangeTime(ctx, historyRepo, "IpV4Addresses", last.LastUpdateTime)
	}

	if stored.LastIpAddressesChangeTime.IsZero() {
		stored.LastIpAddressesChangeTime = lastChangeTime(ctx, historyRepo, "IpAddresses", last.LastUpdateTime)
	}

	return stored
}

// lastChangeTime is when a field last took on a new value, as far back as common.MarkerLookback from `until`, or the zero
// time if it did not, or the history could not be read.
func lastChangeTime(ctx context.Context, historyRepo tracking.TrackableHistoryRepo, field string, until time.Time) time.Time {
	result := historyRepo.Transitions(ctx, tracking.TransitionsQuery{
		From:  until.Add(-common.MarkerLookback),
		To:    until,
		Field: field,
	})

	if result.Error != nil || len(result.Result.Items) == 0 {
		return time.Time{}
	}

	return result.Result.Items[len(result.Result.Items)-1].Time
}

// samplesFromSeries converts the stored traffic fields to samples. A row without counters is skipped.
func samplesFromSeries(series tracking.Series) []traffic.Sample {
	samples := make([]traffic.Sample, 0, len(series.Times))

	for i, t := range series.Times {
		in, okIn := series.Columns[0].Values[i].(int64)
		out, okOut := series.Columns[1].Values[i].(int64)

		if !okIn || !okOut {
			continue
		}

		sample := traffic.Sample{Time: t, BytesIn: uint64(in), BytesOut: uint64(out)}

		if uptime, ok := series.Columns[2].Values[i].(int64); ok && uptime > 0 {
			sample.HostUptimeSeconds = uint64(uptime)
		}

		if speed, ok := series.Columns[3].Values[i].(int64); ok && speed > 0 {
			sample.SpeedBps = uint64(speed)
		}

		samples = append(samples, sample)
	}

	return samples
}

// replayRates feeds stored samples through the same rule as live polls, and returns the rate histories that result.
func replayRates(samples []traffic.Sample) data.NetInterfaceData {
	var ring data.NetInterfaceData

	samples = traffic.DropGlitches(samples)

	for i := 1; i < len(samples); i++ {
		recordRate(&ring, samples[i].Time.Sub(samples[i-1].Time), traffic.Between(samples[i-1], samples[i]))
	}

	return ring
}

// applyRestored takes a restored state into the interface. It runs on the plugin goroutine, before the first poll. What is
// not stored, such as the name and the update time, is left as it is: the update time is the process's own, and
// restoring it would make the interface look polled before it has been.
func (n *NetInterface) applyRestored(state restoredState) {
	stored := state.last.Data.(data.NetInterfaceData)
	d := &n.data

	d.Index = stored.Index
	d.Status = stored.Status
	d.PhysAddress = stored.PhysAddress
	d.IpV4Addresses = stored.IpV4Addresses
	d.LastIpV4AddressChangeTime = stored.LastIpV4AddressChangeTime
	// The list was stored in whatever order the version that wrote it kept it. Polls compare it with a list in the
	// current order, and a different order would look like an address change, and could set off the listeners.
	d.IpAddresses = stored.IpAddresses
	sortIps(d.IpAddresses)
	d.LastIpAddressesChangeTime = stored.LastIpAddressesChangeTime
	// A counter that has been above what 32 bits hold is a 64-bit counter, and the device is known to have them (see highCapacity).
	n.highCapacity = stored.BytesIn > math.MaxUint32 || stored.BytesOut > math.MaxUint32
	d.BytesIn = stored.BytesIn
	d.BytesOut = stored.BytesOut
	d.PacketsIn = stored.PacketsIn
	d.PacketsOut = stored.PacketsOut
	d.ErrorsIn = stored.ErrorsIn
	d.ErrorsOut = stored.ErrorsOut
	d.DiscardsIn = stored.DiscardsIn
	d.DiscardsOut = stored.DiscardsOut
	d.Speed = stored.Speed

	d.CurrentHistoryIndex = state.ring.CurrentHistoryIndex
	d.BytesInRateHistory = state.ring.BytesInRateHistory
	d.BytesOutRateHistory = state.ring.BytesOutRateHistory
	d.RateKnown = state.ring.RateKnown

	// The daily totals are indexed by day relative to the current index, which can start anywhere.
	d.CurrentDayIndex = uint(state.last.LastUpdateTime.Day() - 1)
	n.baselineTime = state.last.LastUpdateTime
}

// dayTotals is the traffic of one calendar day.
type dayTotals struct {
	in  uint64
	out uint64
}

// loadMonthTotals replays the stored samples of the month up to the restored sample, and adds the daily totals they give to
// the interface. It runs after live tracking has started, because the month can be a lot of rows, and adds to what
// live tracking has counted since, which only covers the time after the restored sample. A failure leaves the
// totals counting from the restart.
func (n *NetInterface) loadMonthTotals(historyRepo tracking.TrackableHistoryRepo, until time.Time) {
	// A background restore: nothing waits for it, so it takes fewer of the restore places than the one that gates live
	// tracking does.
	ctx, cancel := context.WithTimeout(tracking.WithBackgroundRestore(context.Background()), common.MonthRestoreTimeout)
	defer cancel()

	totals, err := readMonthTotals(ctx, historyRepo, until)

	if err != nil {
		n.log.Warn("unable to restore the daily totals for the month", "interface", n.id, "error", err)
		return
	}

	err = n.container.EnqueueOnPluginGoRoutine(func() {
		n.addRestoredDailyTotals(totals)
		n.log.Info("restored the daily totals for the month", "interface", n.id, "days", len(totals))
	})

	if err != nil {
		n.log.Warn("unable to apply the restored daily totals", "interface", n.id, "error", err)
	}
}

// readMonthTotals sums the traffic of each calendar day from the start of the month of `until` to `until`, reading a day of
// samples at a time.
func readMonthTotals(ctx context.Context, historyRepo tracking.TrackableHistoryRepo, until time.Time) (map[time.Time]dayTotals, error) {
	totals := make(map[time.Time]dayTotals)
	monthStart := time.Date(until.Year(), until.Month(), 1, 0, 0, 0, 0, until.Location())

	var previous *traffic.Sample

	// A bad reading is held until the next sample, which may be on the next day, has said whether it was (see traffic.Filter).
	var filter traffic.Filter

	for dayStart := monthStart; !dayStart.After(until); dayStart = time.Date(dayStart.Year(), dayStart.Month(), dayStart.Day()+1, 0, 0, 0, 0, dayStart.Location()) {
		dayEnd := time.Date(dayStart.Year(), dayStart.Month(), dayStart.Day()+1, 0, 0, 0, 0, dayStart.Location()).Add(-time.Nanosecond)

		if dayEnd.After(until) {
			dayEnd = until
		}

		series := historyRepo.Range(ctx, tracking.RangeQuery{From: dayStart, To: dayEnd, Fields: trafficFields})

		if series.Error != nil {
			return nil, series.Error
		}

		var released []traffic.Sample

		for _, sample := range samplesFromSeries(series.Result) {
			if good, ok := filter.Push(sample); ok {
				released = append(released, good)
			}
		}

		// The last day has no next sample to judge the held one by, which is then taken as good.
		if !dayEnd.Before(until) {
			if good, ok := filter.Flush(); ok {
				released = append(released, good)
			}
		}

		for _, sample := range released {
			if previous != nil {
				delta := traffic.Between(*previous, sample)

				if delta.Valid {
					elapsed := uint64(sample.Time.Sub(previous.Time) / time.Second)

					for _, segment := range splitAcrossDays(sample.Time, elapsed, delta.BytesIn, delta.BytesOut) {
						t := totals[segment.dayStart]
						t.in += segment.in
						t.out += segment.out
						totals[segment.dayStart] = t
					}
				}
			}

			current := sample
			previous = &current
		}
	}

	return totals, nil
}

// addRestoredDailyTotals adds restored totals to the daily history. Each day goes into the slot that is that many days
// before the slot of the latest update, so it lands correctly however far live tracking has got.
func (n *NetInterface) addRestoredDailyTotals(totals map[time.Time]dayTotals) {
	reference := n.data.LastUpdateTime

	if reference.IsZero() {
		reference = n.baselineTime
	}

	referenceDay := time.Date(reference.Year(), reference.Month(), reference.Day(), 0, 0, 0, 0, reference.Location())

	for day, t := range totals {
		offset := int(referenceDay.Sub(day).Hours()/24 + 0.5)

		if offset < 0 || offset >= data.NetInterfaceDailyHistorySize {
			continue
		}

		slot := (int(n.data.CurrentDayIndex) - offset + data.NetInterfaceDailyHistorySize) % data.NetInterfaceDailyHistorySize
		n.data.DailyBytesIn[slot] += t.in
		n.data.DailyBytesOut[slot] += t.out
	}
}
