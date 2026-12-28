package netmon

import (
	"context"
	"fmt"
	"math"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/avanha/pmaas-plugin-netmon/config"
	"github.com/avanha/pmaas-plugin-netmon/data"
	"github.com/avanha/pmaas-plugin-netmon/entities"
	"github.com/avanha/pmaas-spi"
	"github.com/avanha/pmaas-spi/datasource"
	"github.com/avanha/pmaas-spi/timeline"
	"github.com/avanha/pmaas-spi/tracking"
)

var testDay = time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)

func minute(n int) time.Time { return testDay.Add(time.Duration(n) * time.Minute) }

func column(response spi.DataResponse, name string) *float64 {
	for _, c := range response.Columns {
		if c.Name == name && len(c.Values) > 0 {
			return c.Values[0]
		}
	}

	return nil
}

func TestCurrentResponse_HasTheLiveStateOfAHostAndNoColumnForATimeNeverSet(t *testing.T) {
	state := data.HostData{
		LastUpdateTime: minute(10), Reachability: data.ReachabilityReachable, UptimeSeconds: 3600, PingPacketLoss: 20,
		PingRttAverage: 2500 * time.Microsecond, PingRttMin: time.Millisecond, PingRttMax: 4 * time.Millisecond, PingRttStdDev: 500 * time.Microsecond,
		UnreachableStartCount: 2, LastReachabilityChangeTime: minute(5), LastUnreachableStartTime: minute(3),
	}

	response := currentResponse(state, minute(11))

	for name, want := range map[string]float64{
		"reachability": 1, "uptime_seconds": 3600, "packet_loss": 20, "unreachable_count": 2, "rtt_average": 2.5, "rtt_min": 1, "rtt_max": 4, "rtt_stddev": 0.5,
		"update_time": float64(minute(10).Unix()), "reachability_since": float64(minute(5).Unix()), "last_unreachable_time": float64(minute(3).Unix()),
	} {
		if got := column(response, name); got == nil || math.Abs(*got-want) > 1e-9 {
			t.Errorf("%s: got %v, want %v", name, got, want)
		}
	}

	if column(response, "last_partial_loss_time") != nil {
		t.Error("a time that was never set has no column")
	}

	// A ping with no reply has no round trip time.
	state.PingRttAverage = 0

	if column(currentResponse(state, minute(11)), "rtt_average") != nil {
		t.Error("no reply, no round trip time")
	}

	// A host that has not been polled has nothing.
	if len(currentResponse(data.HostData{}, minute(11)).Columns) != 0 {
		t.Error("not polled yet")
	}
}

func TestReachabilityState_IsUpOrDownAndNotKnownOrNotANumberIsNoData(t *testing.T) {
	for name, c := range map[string]struct {
		value any
		state int
		ok    bool
	}{
		"reachable":   {int64(data.ReachabilityReachable), stateUp, true},
		"unreachable": {int64(data.ReachabilityUnreachable), stateDown, true},
		"unknown":     {int64(data.ReachabilityUnknown), timeline.NoData, true},
		"as an int":   {data.ReachabilityReachable, stateUp, true},
		"not stored":  {nil, 0, false},
		"a string":    {"UP", 0, false},
	} {
		if state, ok := reachabilityState(c.value); state != c.state || ok != c.ok {
			t.Errorf("%s: got %d %v, want %d %v", name, state, ok, c.state, c.ok)
		}
	}
}

// reachabilityRepo has the changes of the reachability, and the times of the rows, which is what a timeline asks for.
type reachabilityRepo struct {
	tracking.TrackableHistoryRepo

	changes tracking.Transitions
	rows    []time.Time
}

func (r *reachabilityRepo) Transitions(context.Context, tracking.TransitionsQuery) tracking.ResultOrError[tracking.Transitions] {
	return tracking.ResultOrError[tracking.Transitions]{Result: r.changes}
}

func (r *reachabilityRepo) Range(_ context.Context, query tracking.RangeQuery) tracking.ResultOrError[tracking.Series] {
	var series tracking.Series

	for _, row := range r.rows {
		if !row.Before(query.From) && !row.After(query.To) {
			series.Times = append(series.Times, row)
		}
	}

	return tracking.ResultOrError[tracking.Series]{Result: series}
}

func (r *reachabilityRepo) SampleAsOf(context.Context, time.Time) tracking.ResultOrError[tracking.DataSample] {
	return tracking.ResultOrError[tracking.DataSample]{Error: tracking.ErrNoData}
}

func rowsEvery(from int, to int, step int) []time.Time {
	var rows []time.Time

	for m := from; m <= to; m += step {
		rows = append(rows, minute(m))
	}

	return rows
}

func TestQueryState_IsWhenTheHostWasUpAndDownAndNoDataWhileTheServerWasNotRunning(t *testing.T) {
	// Up, down from minute 30 to 40, up again. Rows every minute, except none from minute 60 to 100.
	repo := &reachabilityRepo{
		changes: tracking.Transitions{Start: int64(data.ReachabilityReachable), Items: []tracking.Transition{
			{Time: minute(30), Value: int64(data.ReachabilityUnreachable)}, {Time: minute(40), Value: int64(data.ReachabilityReachable)}}},
		rows: append(rowsEvery(0, 59, 1), rowsEvery(100, 120, 1)...),
	}

	response, err := queryState(context.Background(), repo, spi.DataRequest{From: minute(0), To: minute(120)}, minute(1000), 3*time.Minute)

	if err != nil {
		t.Fatal(err)
	}

	// Up, down, up until the rows stop (a row holds three minutes), no data, then up.
	wantStart := []float64{0, 30, 40, 62, 100}
	wantEnd := []float64{30, 40, 62, 100, 120}
	wantState := []float64{stateUp, stateDown, stateUp, math.NaN(), stateUp}

	if len(response.Times) != len(wantStart) {
		t.Fatalf("rows: %v", response.Times)
	}

	for i := range wantStart {
		if response.Times[i] != float64(minute(int(wantStart[i])).Unix()) {
			t.Errorf("row %d starts at %v", i, response.Times[i])
		}

		if end := response.Columns[1].Values[i]; end == nil || *end != float64(minute(int(wantEnd[i])).Unix()) {
			t.Errorf("row %d ends at %v", i, end)
		}

		state := response.Columns[0].Values[i]

		if math.IsNaN(wantState[i]) != (state == nil) || (state != nil && *state != wantState[i]) {
			t.Errorf("row %d state %v, want %v", i, state, wantState[i])
		}
	}
}

func TestReachabilityTimeline_IsOfTheReachabilityFieldAndTakesTheHoldItIsGiven(t *testing.T) {
	config := reachabilityTimeline(3 * time.Minute)

	if config.Field != "Reachability" || config.RowField != "Reachability" || config.Hold != 3*time.Minute || config.StateOf == nil {
		t.Errorf("%+v", config)
	}
}

func TestPingSpecs_AreInMillisecondsAndAZeroRoundTripIsAGap(t *testing.T) {
	series := tracking.Series{
		Times: []time.Time{minute(0), minute(1)},
		Columns: []tracking.SeriesColumn{
			{Values: []any{int64(2000000), int64(0)}}, {Values: []any{int64(1000000), int64(0)}},
			{Values: []any{int64(3000000), int64(0)}}, {Values: []any{0.0, 100.0}}},
	}

	names := map[string]bool{}
	response := responseOfPing(series)

	for _, c := range response.Columns {
		names[c.Name] = true
	}

	for _, name := range []string{"rtt_average", "rtt_min", "rtt_max", "packet_loss"} {
		if !names[name] {
			t.Errorf("no column %s", name)
		}
	}

	rtt := response.Columns[0]

	if rtt.Unit != "ms" || rtt.Values[0] == nil || math.Abs(*rtt.Values[0]-2) > 1e-9 || rtt.Values[1] != nil {
		t.Errorf("2 ms and then a gap: %+v", rtt)
	}

	// Loss is a percent: zero is a real value.
	loss := response.Columns[3]

	if loss.Values[0] == nil || *loss.Values[0] != 0 || *loss.Values[1] != 100 {
		t.Errorf("loss: %+v", loss)
	}
}

func responseOfPing(series tracking.Series) spi.DataResponse {
	return datasource.Response(series, pingSpecs)
}

func TestRegisterDataSources_TheHostHasTheCurrentPingAndStateSources(t *testing.T) {
	container := newFakeContainer(t)
	instance := &plugin{container: container}

	instance.registerDataSources()

	got := container.dataSources[entities.HostType]

	if !reflect.DeepEqual(got, []string{entities.CurrentSource, entities.PingSource, entities.StateSource}) {
		t.Errorf("%v", got)
	}
}

func TestStart_EachHostIsGivenAViewWhoseValueIsWhatItsPageIsDrawnFrom(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		conf := config.PluginConfig{}
		conf.AddHost("router", "10.0.0.1").UseProber(newProber(true))

		p, container := started(t, conf)

		container.mu.Lock()
		views := len(container.views)
		var view spi.EntityViewFunc

		for _, v := range container.views {
			view = v
		}

		container.mu.Unlock()

		if views != 1 {
			t.Fatalf("a view for the host: %d", views)
		}

		made, err := view()

		if err != nil || made.Value == nil || !strings.Contains(fmt.Sprintf("%T", made.Value), "hostWithInterfaces") || made.Key == "" {
			t.Errorf("%v %T %q", err, made.Value, made.Key)
		}

		stop(t, p)
	})
}
