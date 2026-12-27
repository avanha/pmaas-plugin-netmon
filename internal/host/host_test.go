package host

import (
	"context"
	"errors"
	"log/slog"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/avanha/pmaas-plugin-netmon/config"
	"github.com/avanha/pmaas-plugin-netmon/data"
	spi "github.com/avanha/pmaas-spi"
	"github.com/avanha/pmaas-spi/tracking"
)

type fakeContainer struct {
	spi.IPMAASContainer
	mutex sync.Mutex
}

// EnqueueOnPluginGoRoutine runs the function one at a time, as the plugin goroutine would.
func (c *fakeContainer) EnqueueOnPluginGoRoutine(fn func()) error {
	go func() {
		c.mutex.Lock()
		defer c.mutex.Unlock()
		fn()
	}()

	return nil
}

type fakeRepo struct {
	tracking.TrackableHistoryRepo
	sample      tracking.ResultOrError[tracking.DataSample]
	transitions tracking.ResultOrError[tracking.Transitions]
	delay       time.Duration
	// restoreMarked is whether the last SampleAsOf call came from a foreground restore context.
	restoreMarked atomic.Bool
}

func (r *fakeRepo) SampleAsOf(ctx context.Context, at time.Time) tracking.ResultOrError[tracking.DataSample] {
	r.restoreMarked.Store(tracking.IsRestore(ctx) && !tracking.IsBackgroundRestore(ctx))
	time.Sleep(r.delay)
	return r.sample
}

func (r *fakeRepo) Transitions(ctx context.Context, query tracking.TransitionsQuery) tracking.ResultOrError[tracking.Transitions] {
	return r.transitions
}

func newTestHost() *Host {
	return NewHost(slog.New(slog.DiscardHandler), "h", config.Host{Name: "Router", IpAddress: "10.0.0.1"},
		tracking.Config{}, &fakeContainer{})
}

var changeTime = time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC)

func TestHost_RestoreAppliesTheStoredStateAndKeepsTheRest(t *testing.T) {
	h := newTestHost()
	h.data.PingStatus = "keep"
	h.data.UnreachableStartCount = 3

	repo := &fakeRepo{sample: tracking.ResultOrError[tracking.DataSample]{Result: tracking.DataSample{Data: data.HostData{
		Name:                       "wrong",
		UptimeSeconds:              4000,
		PingPacketLoss:             100,
		Reachability:               data.ReachabilityUnreachable,
		LastReachabilityChangeTime: changeTime,
		LastUnreachableStartTime:   changeTime,
		LastUpdateTime:             changeTime,
	}}}}

	if err := h.SetHistoryRepo(repo); err != nil {
		t.Fatal(err)
	}

	h.WaitForInitialLoad()

	got := h.HostData()

	if got.Reachability != data.ReachabilityUnreachable || got.UptimeSeconds != 4000 || got.PingPacketLoss != 100 {
		t.Errorf("state not restored: %+v", got)
	}

	if !got.LastReachabilityChangeTime.Equal(changeTime) || !got.LastUnreachableStartTime.Equal(changeTime) {
		t.Errorf("markers not restored: %+v", got)
	}

	if got.Name != "Router" || got.IpAddress != "10.0.0.1" || got.PingStatus != "keep" || got.UnreachableStartCount != 3 {
		t.Errorf("fields that are not stored must be left alone: %+v", got)
	}

	if !got.LastUpdateTime.IsZero() {
		t.Errorf("the update time is the process's own poll time, and must not be restored: %v", got.LastUpdateTime)
	}
}

func TestHost_RestoreFillsReachabilityMarkersFromTransitionsWhenTheyWereNeverStored(t *testing.T) {
	h := newTestHost()
	down := changeTime
	up := changeTime.Add(time.Hour)

	repo := &fakeRepo{
		sample: tracking.ResultOrError[tracking.DataSample]{Result: tracking.DataSample{Data: data.HostData{
			Reachability: data.ReachabilityReachable,
		}}},
		transitions: tracking.ResultOrError[tracking.Transitions]{Result: tracking.Transitions{Items: []tracking.Transition{
			{Time: down, Value: int64(data.ReachabilityUnreachable)},
			{Time: up, Value: int64(data.ReachabilityReachable)},
		}}},
	}

	_ = h.SetHistoryRepo(repo)
	h.WaitForInitialLoad()

	got := h.HostData()

	if !got.LastReachabilityChangeTime.Equal(up) {
		t.Errorf("last change should be the latest transition, got %v", got.LastReachabilityChangeTime)
	}

	if !got.LastUnreachableStartTime.Equal(down) {
		t.Errorf("last unreachable start should be the transition to unreachable, got %v", got.LastUnreachableStartTime)
	}
}

func TestHost_RestoreFailureOrNoHistoryOpensTheGateAndChangesNothing(t *testing.T) {
	for name, repoError := range map[string]error{"no data": tracking.ErrNoData, "failure": errors.New("db down")} {
		h := newTestHost()
		_ = h.SetHistoryRepo(&fakeRepo{sample: tracking.ResultOrError[tracking.DataSample]{Error: repoError}})

		start := time.Now()
		h.WaitForInitialLoad()

		if time.Since(start) > 2*time.Second {
			t.Errorf("%s: live tracking was held back after the restore failed", name)
		}

		if h.HostData().Reachability != data.ReachabilityUnknown {
			t.Errorf("%s: a failed restore must change nothing", name)
		}
	}
}

func TestHost_WithoutAHistoryRepoLiveTrackingStartsAtOnce(t *testing.T) {
	h := newTestHost()
	start := time.Now()
	h.WaitForInitialLoad()

	if time.Since(start) > time.Second {
		t.Fatal("WaitForInitialLoad waited although there is no history to restore")
	}
}

func TestHost_AHistoryRepoThatArrivesAfterLiveTrackingStartedIsNotRestored(t *testing.T) {
	h := newTestHost()
	h.WaitForInitialLoad()

	_ = h.SetHistoryRepo(&fakeRepo{sample: tracking.ResultOrError[tracking.DataSample]{Result: tracking.DataSample{
		Data: data.HostData{Reachability: data.ReachabilityUnreachable}}}})
	time.Sleep(50 * time.Millisecond)

	if h.HostData().Reachability != data.ReachabilityUnknown {
		t.Fatal("a restore must never overwrite live data")
	}
}

func TestHostDataToInsertArgs_MatchesTheTrackedFieldsInOrder(t *testing.T) {
	var tracked []string

	for i := 0; i < data.HostDataType.NumField(); i++ {
		field := data.HostDataType.Field(i)

		if _, ok := field.Tag.Lookup("track"); ok {
			tracked = append(tracked, field.Name)
		}
	}

	var sample any = data.HostData{LastUpdateTime: changeTime, LastReachabilityChangeTime: changeTime}
	args, err := data.HostDataToInsertArgs(&sample)

	if err != nil {
		t.Fatal(err)
	}

	if len(args) != len(tracked) {
		t.Fatalf("%d args for %d tracked fields %v", len(args), len(tracked), tracked)
	}

	for i, name := range tracked {
		isMarker := reflect.ValueOf(data.HostData{}).FieldByName(name).Type() == reflect.TypeFor[time.Time]() && name != "LastUpdateTime"
		_, isTime := args[i].(time.Time)

		switch {
		case name == "LastReachabilityChangeTime" && !isTime:
			t.Errorf("arg %d (%s) should be the time that was set", i, name)
		case isMarker && name != "LastReachabilityChangeTime" && args[i] != nil:
			t.Errorf("arg %d (%s) was never set, so it should be nil, got %v", i, name, args[i])
		}
	}
}

func TestHost_ExpectedRepoArrivingAfterTheFirstScanStartedWaitingStillRestores(t *testing.T) {
	h := newTestHost()
	h.ExpectHistory()

	released := make(chan struct{})

	go func() {
		h.WaitForInitialLoad() // the scan starts straight away, with no start delay
		close(released)
	}()

	time.Sleep(50 * time.Millisecond)

	select {
	case <-released:
		t.Fatal("live tracking started before the expected repo arrived")
	default:
	}

	_ = h.SetHistoryRepo(&fakeRepo{sample: tracking.ResultOrError[tracking.DataSample]{Result: tracking.DataSample{
		Data: data.HostData{Reachability: data.ReachabilityUnreachable, UptimeSeconds: 77}}}})

	select {
	case <-released:
	case <-time.After(5 * time.Second):
		t.Fatal("live tracking was never released")
	}

	if got := h.HostData(); got.Reachability != data.ReachabilityUnreachable || got.UptimeSeconds != 77 {
		t.Errorf("the state must be restored before live tracking starts: %+v", got)
	}
}

func TestHost_ExpectedButTheProviderDeclinesReleasesLiveTrackingAtOnce(t *testing.T) {
	h := newTestHost()
	h.ExpectHistory()
	_ = h.SetHistoryRepo(nil)

	start := time.Now()
	h.WaitForInitialLoad()

	if time.Since(start) > time.Second {
		t.Fatal("a host that was told there will be no repo must not wait")
	}

	_ = h.SetHistoryRepo(&fakeRepo{sample: tracking.ResultOrError[tracking.DataSample]{Result: tracking.DataSample{
		Data: data.HostData{Reachability: data.ReachabilityUnreachable}}}})
	time.Sleep(50 * time.Millisecond)

	if h.HostData().Reachability != data.ReachabilityUnknown {
		t.Fatal("no restore may happen after the provider declined")
	}
}

func TestHost_RestoreQueriesAreMarkedSoTheProviderCanLimitThem(t *testing.T) {
	h := newTestHost()
	repo := &fakeRepo{sample: tracking.ResultOrError[tracking.DataSample]{Result: tracking.DataSample{
		Data: data.HostData{Reachability: data.ReachabilityReachable}}}}

	_ = h.SetHistoryRepo(repo)
	h.WaitForInitialLoad()

	if !repo.restoreMarked.Load() {
		t.Fatal("the host's restore queries must be marked as a foreground restore")
	}
}
