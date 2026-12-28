package netinterface

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/avanha/pmaas-plugin-netmon/config"
	"github.com/avanha/pmaas-plugin-netmon/data"
	netmonevents "github.com/avanha/pmaas-plugin-netmon/events"
	"github.com/avanha/pmaas-plugin-netmon/internal/common"
	"github.com/avanha/pmaas-plugin-netmon/internal/traffic"
	spi "github.com/avanha/pmaas-spi"
	"github.com/avanha/pmaas-spi/tracking"
)

type fakeContainer struct {
	spi.IPMAASContainer
	mutex sync.Mutex
}

func (c *fakeContainer) EnqueueOnPluginGoRoutine(fn func()) error {
	go func() {
		c.mutex.Lock()
		defer c.mutex.Unlock()
		fn()
	}()

	return nil
}

// fakeRepo serves stored samples the way the dblog reader does.
type fakeRepo struct {
	tracking.TrackableHistoryRepo
	asOf    tracking.DataSample
	samples []traffic.Sample

	// transitions is what Transitions returns for each field; a field that is not there has none. transitionsError, if
	// set, is returned for every field.
	transitions      map[string][]tracking.Transition
	transitionsError error
	transitionCalls  []tracking.TransitionsQuery

	marksMutex sync.Mutex
	// foregroundCalls and backgroundCalls count the queries by the kind of restore they were marked as.
	foregroundCalls, backgroundCalls int
}

func (r *fakeRepo) record(ctx context.Context) {
	r.marksMutex.Lock()
	defer r.marksMutex.Unlock()

	if tracking.IsBackgroundRestore(ctx) {
		r.backgroundCalls++
	} else if tracking.IsRestore(ctx) {
		r.foregroundCalls++
	}
}

func (r *fakeRepo) SampleAsOf(ctx context.Context, at time.Time) tracking.ResultOrError[tracking.DataSample] {
	r.record(ctx)
	if r.asOf.Data == nil {
		return tracking.ResultOrError[tracking.DataSample]{Error: tracking.ErrNoData}
	}

	return tracking.ResultOrError[tracking.DataSample]{Result: r.asOf}
}

func (r *fakeRepo) Transitions(ctx context.Context, query tracking.TransitionsQuery) tracking.ResultOrError[tracking.Transitions] {
	r.record(ctx)

	r.marksMutex.Lock()
	r.transitionCalls = append(r.transitionCalls, query)
	r.marksMutex.Unlock()

	if r.transitionsError != nil {
		return tracking.ResultOrError[tracking.Transitions]{Error: r.transitionsError}
	}

	return tracking.ResultOrError[tracking.Transitions]{Result: tracking.Transitions{Items: r.transitions[query.Field]}}
}

func (r *fakeRepo) Range(ctx context.Context, query tracking.RangeQuery) tracking.ResultOrError[tracking.Series] {
	r.record(ctx)
	series := tracking.Series{Columns: make([]tracking.SeriesColumn, len(query.Fields))}

	for _, s := range r.samples {
		if s.Time.Before(query.From) || s.Time.After(query.To) {
			continue
		}

		series.Times = append(series.Times, s.Time)
		values := []any{int64(s.BytesIn), int64(s.BytesOut), int64(s.HostUptimeSeconds), int64(s.SpeedBps)}

		for i := range series.Columns {
			var v any = values[i]

			if i >= 2 && values[i].(int64) == 0 {
				v = nil
			}

			series.Columns[i].Values = append(series.Columns[i].Values, v)
		}
	}

	return tracking.ResultOrError[tracking.Series]{Result: series}
}

var base = time.Date(2026, 12, 10, 9, 0, 0, 0, time.Local)

// steadyRun is samples every minute with the counters rising by 6000 in and 1200 out per minute.
func steadyRun(count int, startIn uint64) []traffic.Sample {
	samples := make([]traffic.Sample, count)

	for i := range samples {
		samples[i] = traffic.Sample{
			Time:              base.Add(time.Duration(i) * time.Minute),
			BytesIn:           startIn + uint64(i)*6000,
			BytesOut:          uint64(i) * 1200,
			HostUptimeSeconds: 1_000_000 + uint64(i)*60,
		}
	}

	return samples
}

func TestRecordRate_NormalSamplesFillSlotsAndGapsLeaveThemEmpty(t *testing.T) {
	var d data.NetInterfaceData
	ok := traffic.Delta{BytesIn: 6000, BytesOut: 600, Valid: true}

	recordRate(&d, time.Minute, ok)
	recordRate(&d, time.Minute, ok)

	if d.CurrentHistoryIndex != 2 || !d.RateKnownAt(1) || !d.RateKnownAt(2) || d.BytesInRateHistory[2] != 100 || d.BytesOutRateHistory[2] != 10 {
		t.Fatalf("normal samples must record rates: %+v", d)
	}

	// A five-minute gap: its five slots are empty, and the rate over the whole gap is not recorded as a rate.
	recordRate(&d, 5*time.Minute, traffic.Delta{BytesIn: 600000, Valid: true})

	for slot := uint(3); slot <= 7; slot++ {
		if d.RateKnownAt(slot) || d.BytesInRateHistory[slot] != 0 {
			t.Errorf("slot %d spans the gap and must be empty", slot)
		}
	}

	if d.CurrentHistoryIndex != 7 {
		t.Errorf("the ring should step by the intervals the gap spans, got index %d", d.CurrentHistoryIndex)
	}

	// A delta that cannot be compared leaves its slot empty too.
	recordRate(&d, time.Minute, traffic.Delta{})

	if d.CurrentRateKnown() || d.CurrentHistoryIndex != 8 {
		t.Errorf("an invalid delta must leave an empty slot: %+v", d)
	}
}

func TestRecordRate_AGapLongerThanTheRingClearsItAll(t *testing.T) {
	var d data.NetInterfaceData

	for range 10 {
		recordRate(&d, time.Minute, traffic.Delta{BytesIn: 60, Valid: true})
	}

	recordRate(&d, 3*time.Hour, traffic.Delta{BytesIn: 1, Valid: true})

	if d.RateKnown != 0 {
		t.Errorf("after a gap longer than the ring nothing is known, got %b", d.RateKnown)
	}
}

func TestReplayRates_GivesTheSameRingAsLivePolls(t *testing.T) {
	replayed := replayRates(steadyRun(20, 0))

	if replayed.CurrentHistoryIndex != 19 {
		t.Fatalf("19 intervals should step the index to 19, got %d", replayed.CurrentHistoryIndex)
	}

	if replayed.BytesInRateHistory[19] != 100 || replayed.BytesOutRateHistory[19] != 20 || !replayed.RateKnownAt(19) {
		t.Errorf("unexpected replayed rate: %+v", replayed)
	}

	if replayed.RateKnownAt(0) {
		t.Error("slot 0 was never written and must be unknown")
	}
}

func TestReplayRates_ADeviceRestartInTheHistoryIsNotASpike(t *testing.T) {
	samples := steadyRun(6, 5_000_000_000)
	samples[3].BytesIn, samples[3].BytesOut, samples[3].HostUptimeSeconds = 900, 300, 30 // the device restarted
	samples[4].BytesIn, samples[4].BytesOut, samples[4].HostUptimeSeconds = 6900, 1500, 90
	samples[5].BytesIn, samples[5].BytesOut, samples[5].HostUptimeSeconds = 12900, 2700, 150

	ring := replayRates(samples)

	for slot := uint(1); slot <= 5; slot++ {
		if ring.BytesInRateHistory[slot] > 1_000_000 {
			t.Errorf("slot %d holds a spike of %d", slot, ring.BytesInRateHistory[slot])
		}
	}
}

// onPluginGoroutine runs fn as the plugin goroutine would, so that it does not overlap the background restore that
// also runs there.
func (c *fakeContainer) onPluginGoroutine(fn func()) {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	fn()
}

func newRestorableInterface() (*NetInterface, *fakeContainer) {
	container := &fakeContainer{}
	n := CreateNetInterface(slog.New(slog.DiscardHandler), "h", "if", tracking.Config{},
		config.NetInterface{Name: "eth0", IdentificationMode: config.InterfaceByName}, container)

	return n, container
}

func storedSample(last traffic.Sample) tracking.DataSample {
	return tracking.DataSample{LastUpdateTime: last.Time, Data: data.NetInterfaceData{
		Index:                     7,
		Name:                      "stored-name",
		Status:                    "Up",
		PhysAddress:               "AA:BB",
		IpV4Addresses:             []string{"10.0.0.2"},
		BytesIn:                   last.BytesIn,
		BytesOut:                  last.BytesOut,
		LastUpdateTime:            last.Time,
		LastIpV4AddressChangeTime: base.Add(-24 * time.Hour),
		LastIpAddressesChangeTime: base.Add(-23 * time.Hour),
	}}
}

func TestRestore_AppliesTheStateBeforeTheFirstPollAndLeavesTheRest(t *testing.T) {
	n, container := newRestorableInterface()
	samples := steadyRun(30, 1000)
	last := samples[len(samples)-1]
	repo := &fakeRepo{asOf: storedSample(last), samples: samples}

	if err := n.SetHistoryRepo(repo); err != nil {
		t.Fatal(err)
	}

	if !n.WaitForInitialLoad(5 * time.Second) {
		t.Fatal("the restore should have finished")
	}

	var got data.NetInterfaceData
	container.onPluginGoroutine(func() { got = n.InterfaceData() })

	if got.Status != "Up" || got.Index != 7 || got.BytesIn != last.BytesIn || got.IpV4Addresses[0] != "10.0.0.2" {
		t.Errorf("state not restored: %+v", got)
	}

	if !got.LastIpV4AddressChangeTime.Equal(base.Add(-24 * time.Hour)) {
		t.Errorf("marker not restored: %v", got.LastIpV4AddressChangeTime)
	}

	if got.Name == "stored-name" {
		t.Error("the configured name must not be replaced")
	}

	if !got.LastUpdateTime.IsZero() {
		t.Error("the update time is the process's own and must not be restored")
	}

	if !got.CurrentRateKnown() || got.BytesInRateHistory[got.CurrentHistoryIndex] != 100 {
		t.Errorf("the rate history should be restored: %+v", got.GetBytesInRateHistory(5))
	}
}

func TestRestore_AFirstPollAfterARestoreRaisesNoFalseEventsAndMeasuresFromTheBaseline(t *testing.T) {
	n, container := newRestorableInterface()
	samples := steadyRun(30, 1000)
	last := samples[len(samples)-1]
	_ = n.SetHistoryRepo(&fakeRepo{asOf: storedSample(last), samples: samples})
	n.WaitForInitialLoad(5 * time.Second)

	// The first poll, a few minutes after the stored sample, with the same status and address.
	ifData := &common.IfData{Index: 7, OperStatus: 1, PhysAddress: "AA:BB", Speed: 1_000_000_000,
		HCInOctets: last.BytesIn + 180_000, HCOutOctets: last.BytesOut + 36_000}
	var events []any
	var got data.NetInterfaceData

	container.onPluginGoroutine(func() {
		n.baselineTime = time.Now().Add(-3 * time.Minute)
		n.Update(&common.HostData{UptimeSeconds: 1_100_000}, ifData, &netmonevents.HostEvent{}, &events)
		got = n.InterfaceData()
	})

	for _, e := range events {
		if _, ok := e.(netmonevents.HostInterfaceStatusChangeEvent); ok {
			t.Error("the restored status must prevent a false status change event")
		}
	}

	if got.CurrentRateKnown() {
		t.Error("a poll after a gap of 3 intervals must not record a rate")
	}

	if got.HostUptimeSeconds != 1_100_000 || got.Speed != 1_000_000_000 {
		t.Errorf("uptime and speed should be recorded: %+v", got)
	}

	_, month := got.GetCurrentMonthTotalBytes()

	if month == 0 {
		t.Error("the traffic since the baseline should reach the daily totals even though it has no rate")
	}
}

func TestRestore_NoHistoryOrANilRepoDoesNotHoldLiveTracking(t *testing.T) {
	n, container := newRestorableInterface()
	_ = n.SetHistoryRepo(&fakeRepo{})
	start := time.Now()

	if !n.WaitForInitialLoad(5*time.Second) || time.Since(start) > 2*time.Second {
		t.Fatal("a repo with no data must release live tracking at once")
	}

	container.onPluginGoroutine(func() {
		if n.InterfaceData().CurrentHistoryIndex != 0 {
			t.Error("nothing should have changed")
		}
	})

	other, _ := newRestorableInterface()
	_ = other.SetHistoryRepo(nil)

	if !other.WaitForInitialLoad(time.Hour) {
		t.Fatal("no repo means nothing to wait for")
	}
}

func TestReadMonthTotals_SumsEachCalendarDayAndSkipsInvalidSteps(t *testing.T) {
	// Two days of samples every 10 minutes at 600 bytes in per minute, with one counter reset in the middle.
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.Local)
	var samples []traffic.Sample

	for i := 0; i < 2*144; i++ {
		samples = append(samples, traffic.Sample{
			Time:              start.Add(time.Duration(i) * 10 * time.Minute),
			BytesIn:           uint64(i) * 6000,
			BytesOut:          uint64(i) * 600,
			HostUptimeSeconds: uint64(math.MaxInt32),
		})
	}

	until := samples[len(samples)-1].Time
	totals, err := readMonthTotals(context.Background(), &fakeRepo{samples: samples}, until)

	if err != nil {
		t.Fatal(err)
	}

	day1 := totals[start]
	day2 := totals[start.AddDate(0, 0, 1)]

	// Day one has 144 intervals: the one from 23:50 to midnight ends at 00:00 of day two, but it all happened on day one.
	if day1.in != 144*6000 {
		t.Errorf("day 1 in: expected %d, got %d", 144*6000, day1.in)
	}

	// Day two has the 143 intervals after that, since the first sample of the month has nothing before it.
	if day2.in != 143*6000 {
		t.Errorf("day 2 in: expected %d, got %d", 143*6000, day2.in)
	}
}

func TestAddRestoredDailyTotals_PutsEachDayInTheSlotThatManyDaysBack(t *testing.T) {
	n, _ := newRestorableInterface()
	n.baselineTime = time.Date(2026, 12, 10, 12, 0, 0, 0, time.Local)
	n.data.CurrentDayIndex = 9 // the 10th

	day := func(d int) time.Time { return time.Date(2026, 12, d, 0, 0, 0, 0, time.Local) }

	n.addRestoredDailyTotals(map[time.Time]dayTotals{
		day(10): {in: 1000, out: 100},
		day(9):  {in: 900, out: 90},
		day(1):  {in: 100, out: 10},
	})

	if n.data.DailyBytesIn[9] != 1000 || n.data.DailyBytesIn[8] != 900 || n.data.DailyBytesIn[0] != 100 {
		t.Fatalf("unexpected slots %v", n.data.DailyBytesIn[:11])
	}

	// Live tracking counted some of the 10th first: the restored part is added to it, not put over it.
	n.data.LastUpdateTime = time.Date(2026, 12, 10, 12, 30, 0, 0, time.Local)
	n.data.DailyBytesIn[9] = 50
	n.addRestoredDailyTotals(map[time.Time]dayTotals{day(10): {in: 1000}})

	if n.data.DailyBytesIn[9] != 1050 {
		t.Errorf("restored totals must be added to the live ones, got %d", n.data.DailyBytesIn[9])
	}

	in, _ := n.data.GetCurrentMonthTotalBytes()

	if in != 1050+900+100 {
		t.Errorf("the month total should add the days up, got %d", in)
	}
}

func TestRestore_ExpectedRepoArrivingAfterTheFirstPollStartedWaitingStillRestores(t *testing.T) {
	n, container := newRestorableInterface()
	n.ExpectHistory()
	samples := steadyRun(30, 1000)

	released := make(chan bool)

	go func() { released <- n.WaitForInitialLoad(5 * time.Second) }()

	time.Sleep(50 * time.Millisecond)

	select {
	case <-released:
		t.Fatal("live tracking started before the expected repo arrived")
	default:
	}

	_ = n.SetHistoryRepo(&fakeRepo{asOf: storedSample(samples[len(samples)-1]), samples: samples})

	if !<-released {
		t.Fatal("the restore should have finished within the wait")
	}

	var got data.NetInterfaceData
	container.onPluginGoroutine(func() { got = n.InterfaceData() })

	if got.Status != "Up" || !got.CurrentRateKnown() {
		t.Errorf("state not restored before live tracking was released: %+v", got)
	}
}

func TestRestore_ExpectedButTheProviderDeclinesDoesNotWait(t *testing.T) {
	n, _ := newRestorableInterface()
	n.ExpectHistory()
	_ = n.SetHistoryRepo(nil)

	start := time.Now()

	if !n.WaitForInitialLoad(time.Hour) || time.Since(start) > time.Second {
		t.Fatal("an interface told there will be no repo must not wait")
	}
}

func TestReadMonthTotals_QueriesAreBackgroundRestoresAndTheStateReadsForegroundOnes(t *testing.T) {
	samples := steadyRun(10, 0)
	repo := &fakeRepo{asOf: storedSample(samples[len(samples)-1]), samples: samples}

	if _, err := readState(tracking.WithRestore(context.Background()), repo, time.Now()); err != nil {
		t.Fatal(err)
	}

	n, _ := newRestorableInterface()
	n.baselineTime = samples[len(samples)-1].Time

	repo.marksMutex.Lock()
	foreground := repo.foregroundCalls
	repo.marksMutex.Unlock()

	if foreground != 2 {
		t.Errorf("reading the state makes 2 foreground restore queries, got %d", foreground)
	}

	// loadMonthTotals makes its own background context.
	n.loadMonthTotals(repo, samples[len(samples)-1].Time)

	repo.marksMutex.Lock()
	defer repo.marksMutex.Unlock()

	if repo.backgroundCalls == 0 {
		t.Error("the month's totals must be read with background restore queries")
	}

	if repo.foregroundCalls != 2 {
		t.Errorf("the month's totals must not use the foreground places, got %d foreground queries", repo.foregroundCalls)
	}
}

// withoutMarkers is a stored sample from before the address change times were stored.
func withoutMarkers(sample tracking.DataSample) tracking.DataSample {
	stored := sample.Data.(data.NetInterfaceData)
	stored.LastIpV4AddressChangeTime = time.Time{}
	stored.LastIpAddressesChangeTime = time.Time{}
	sample.Data = stored

	return sample
}

func TestRestore_AddressChangeTimesFromRowsThatPredateThemComeFromTheHistoryOfTheAddresses(t *testing.T) {
	samples := steadyRun(30, 1000)
	last := samples[len(samples)-1]
	earlier := base.Add(-72 * time.Hour)
	latest := base.Add(-30 * time.Hour)
	repo := &fakeRepo{
		asOf:    withoutMarkers(storedSample(last)),
		samples: samples,
		transitions: map[string][]tracking.Transition{
			"IpV4Addresses": {{Time: earlier, Value: "10.0.0.1"}, {Time: latest, Value: "10.0.0.2"}},
			"IpAddresses":   {{Time: earlier, Value: "10.0.0.1"}},
		},
	}

	state, err := readState(context.Background(), repo, time.Now())

	if err != nil {
		t.Fatal(err)
	}

	restored := state.last.Data.(data.NetInterfaceData)

	if !restored.LastIpV4AddressChangeTime.Equal(latest) {
		t.Errorf("the IPv4 change time should be the last transition, got %v", restored.LastIpV4AddressChangeTime)
	}

	if !restored.LastIpAddressesChangeTime.Equal(earlier) {
		t.Errorf("the address change time should be its last transition, got %v", restored.LastIpAddressesChangeTime)
	}

	for _, query := range repo.transitionCalls {
		if !query.To.Equal(last.Time) || !query.From.Equal(last.Time.Add(-common.MarkerLookback)) {
			t.Errorf("the search should end at the stored sample and go back %v, got %+v", common.MarkerLookback, query)
		}
	}
}

func TestRestore_StoredAddressChangeTimesAreUsedAsTheyAreWithoutReadingTheHistory(t *testing.T) {
	samples := steadyRun(30, 1000)
	repo := &fakeRepo{asOf: storedSample(samples[len(samples)-1]), samples: samples}

	state, err := readState(context.Background(), repo, time.Now())

	if err != nil {
		t.Fatal(err)
	}

	if len(repo.transitionCalls) != 0 {
		t.Errorf("the history of the addresses must not be read when the times are stored: %+v", repo.transitionCalls)
	}

	restored := state.last.Data.(data.NetInterfaceData)

	if !restored.LastIpV4AddressChangeTime.Equal(base.Add(-24*time.Hour)) || !restored.LastIpAddressesChangeTime.Equal(base.Add(-23*time.Hour)) {
		t.Errorf("the stored times must be kept: %+v", restored)
	}
}

func TestRestore_OnlyTheMissingAddressChangeTimeIsLookedUp(t *testing.T) {
	samples := steadyRun(30, 1000)
	stored := storedSample(samples[len(samples)-1])
	data1 := stored.Data.(data.NetInterfaceData)
	data1.LastIpAddressesChangeTime = time.Time{}
	stored.Data = data1
	found := base.Add(-50 * time.Hour)
	repo := &fakeRepo{asOf: stored, samples: samples,
		transitions: map[string][]tracking.Transition{"IpAddresses": {{Time: found, Value: "x"}}}}

	state, err := readState(context.Background(), repo, time.Now())

	if err != nil {
		t.Fatal(err)
	}

	if len(repo.transitionCalls) != 1 || repo.transitionCalls[0].Field != "IpAddresses" {
		t.Errorf("only the missing time should be looked up: %+v", repo.transitionCalls)
	}

	if !state.last.Data.(data.NetInterfaceData).LastIpAddressesChangeTime.Equal(found) {
		t.Error("the looked up time was not used")
	}
}

func TestRestore_AFailedOrEmptyAddressHistoryLeavesTheTimeUnknownAndTheRestoreWorking(t *testing.T) {
	samples := steadyRun(30, 1000)

	for name, repo := range map[string]*fakeRepo{
		"failure":    {asOf: withoutMarkers(storedSample(samples[len(samples)-1])), samples: samples, transitionsError: errors.New("db down")},
		"no changes": {asOf: withoutMarkers(storedSample(samples[len(samples)-1])), samples: samples},
	} {
		state, err := readState(context.Background(), repo, time.Now())

		if err != nil {
			t.Fatalf("%s: the rest of the state must still be restored: %v", name, err)
		}

		restored := state.last.Data.(data.NetInterfaceData)

		if !restored.LastIpV4AddressChangeTime.IsZero() || !restored.LastIpAddressesChangeTime.IsZero() {
			t.Errorf("%s: the times should stay unknown: %+v", name, restored)
		}

		if restored.Status != "Up" {
			t.Errorf("%s: the other state was not restored", name)
		}
	}
}

func TestRestore_ADerivedAddressChangeTimeReachesTheInterfaceAndIsNotResetByTheFirstPoll(t *testing.T) {
	n, container := newRestorableInterface()
	samples := steadyRun(30, 1000)
	changed := base.Add(-100 * time.Hour)
	repo := &fakeRepo{
		asOf:        withoutMarkers(storedSample(samples[len(samples)-1])),
		samples:     samples,
		transitions: map[string][]tracking.Transition{"IpV4Addresses": {{Time: changed, Value: "10.0.0.2"}}},
	}

	_ = n.SetHistoryRepo(repo)
	n.WaitForInitialLoad(5 * time.Second)

	var got data.NetInterfaceData
	var events []any

	container.onPluginGoroutine(func() {
		// A poll that sees the same IPv4 address as the restored state.
		ifData := &common.IfData{OperStatus: 1, IpAddresses: []common.IpMapEntry{{IpVersion: 4, Address: net.ParseIP("10.0.0.2")}}}
		n.Update(&common.HostData{}, ifData, &netmonevents.HostEvent{}, &events)
		got = n.InterfaceData()
	})

	if !got.LastIpV4AddressChangeTime.Equal(changed) {
		t.Errorf("an unchanged address must keep its derived change time, got %v", got.LastIpV4AddressChangeTime)
	}
}

func TestReadMonthTotals_ARowReadAsItsLowestBitsIsNotCountedAndNeitherIsTheClimbBack(t *testing.T) {
	start := time.Date(2026, 12, 1, 23, 58, 0, 0, time.Local)
	const big = 140_000_000_000

	// The bad reading is the last of the first day, and what says it was is on the second.
	samples := []traffic.Sample{
		{Time: start, BytesIn: big, BytesOut: big},
		{Time: start.Add(time.Minute), BytesIn: big + 1000, BytesOut: big + 1000},
		{Time: start.Add(90 * time.Second), BytesIn: 2_800_000_000, BytesOut: 2_700_000_000},
		{Time: start.Add(3 * time.Minute), BytesIn: big + 3000, BytesOut: big + 3000},
	}
	until := samples[len(samples)-1].Time

	totals, err := readMonthTotals(context.Background(), &fakeRepo{samples: samples}, until)

	if err != nil {
		t.Fatal(err)
	}

	var in uint64

	for _, day := range totals {
		in += day.in
	}

	if in != 3000 {
		t.Errorf("in: %d, want 3000", in)
	}
}
