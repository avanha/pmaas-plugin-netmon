package netmon

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/avanha/pmaas-plugin-netmon/data"
	"github.com/avanha/pmaas-plugin-netmon/entities"
	"github.com/avanha/pmaas-plugin-netmon/internal/traffic"
	"github.com/avanha/pmaas-spi"
	"github.com/avanha/pmaas-spi/tracking"
)

// trafficRepo answers a range query with the raw series if it has no bucket, and the bucketed series if it has, and keeps the queries.
type trafficRepo struct {
	tracking.TrackableHistoryRepo

	raw      tracking.ResultOrError[tracking.Series]
	bucketed tracking.ResultOrError[tracking.Series]
	baseline *tracking.DataSample
	queries  []tracking.RangeQuery

	transitions      tracking.ResultOrError[tracking.Transitions]
	transitionsQuery tracking.TransitionsQuery
}

func (r *trafficRepo) Transitions(_ context.Context, query tracking.TransitionsQuery) tracking.ResultOrError[tracking.Transitions] {
	r.transitionsQuery = query

	return r.transitions
}

func (r *trafficRepo) Range(_ context.Context, query tracking.RangeQuery) tracking.ResultOrError[tracking.Series] {
	r.queries = append(r.queries, query)

	if query.Bucket.IsZero() {
		return r.raw
	}

	return r.bucketed
}

func (r *trafficRepo) SampleAsOf(context.Context, time.Time) tracking.ResultOrError[tracking.DataSample] {
	if r.baseline == nil {
		return tracking.ResultOrError[tracking.DataSample]{Error: tracking.ErrNoData}
	}

	return tracking.ResultOrError[tracking.DataSample]{Result: *r.baseline}
}

// counters is a series of rows, each at a minute, with the bytes in and out of each; the uptime and speed are not known.
func counters(rowTimes []time.Time, sampleTimes []time.Time, in []int64, out []int64) tracking.Series {
	series := tracking.Series{Times: rowTimes, Columns: make([]tracking.SeriesColumn, 5)}

	for i := range rowTimes {
		series.Columns[0].Values = append(series.Columns[0].Values, in[i])
		series.Columns[1].Values = append(series.Columns[1].Values, out[i])
		series.Columns[2].Values = append(series.Columns[2].Values, nil)
		series.Columns[3].Values = append(series.Columns[3].Values, nil)

		if sampleTimes != nil {
			series.Columns[4].Values = append(series.Columns[4].Values, sampleTimes[i])
		} else {
			series.Columns[4].Values = append(series.Columns[4].Values, rowTimes[i])
		}
	}

	return series
}

func request(maxPoints int, hours int) spi.DataRequest {
	return spi.DataRequest{From: minute(0), To: minute(60 * hours), MaxPoints: maxPoints, Location: time.UTC}
}

func value(column spi.DataColumn, i int) float64 {
	if column.Values[i] == nil {
		return math.NaN()
	}

	return *column.Values[i]
}

func TestQueryTraffic_IsTheRateBetweenRowsInMegabitsAndAGapWhereItCannotBeKnown(t *testing.T) {
	// Rows at minutes 0, 1, 2, then none until minute 30, then 31. 7.5 MB in a minute is 1 Mbps, which is 1,000,000 bits per second.
	rows := []time.Time{minute(0), minute(1), minute(2), minute(30), minute(31)}
	repo := &trafficRepo{raw: tracking.ResultOrError[tracking.Series]{Result: counters(rows, nil,
		[]int64{0, 7_500_000, 15_000_000, 30_000_000, 37_500_000}, []int64{0, 750_000, 750_000, 750_000, 1_500_000})}}

	response, err := queryTraffic(context.Background(), repo, request(100, 1), time.Minute)

	if err != nil {
		t.Fatal(err)
	}

	in, out := response.Columns[0], response.Columns[1]

	if in.Name != "rate_in" || in.Unit != "bps" || out.Name != "rate_out" {
		t.Fatalf("columns: %+v %+v", in, out)
	}

	// The first has nothing before it; the next two are 1 Mbps in; minute 30 is after a silence; minute 31 is 1 Mbps in.
	for i, want := range []float64{math.NaN(), 1e6, 1e6, math.NaN(), 1e6} {
		got := value(in, i)

		if math.IsNaN(want) != math.IsNaN(got) || (!math.IsNaN(want) && math.Abs(got-want) > 1e-9) {
			t.Errorf("rate in at %d: got %v, want %v", i, got, want)
		}
	}

	if got := value(out, 1); math.Abs(got-1e5) > 1e-6 || value(out, 2) != 0 {
		t.Errorf("rate out: %v %v", got, value(out, 2))
	}

	if response.Times[2] != float64(minute(2).Unix()) {
		t.Errorf("a row is plotted at its time: %v", response.Times)
	}
}

func TestQueryTraffic_TheFirstRowIsComparedWithTheSampleBeforeTheRange(t *testing.T) {
	repo := &trafficRepo{
		raw:      tracking.ResultOrError[tracking.Series]{Result: counters([]time.Time{minute(1)}, nil, []int64{7_500_000}, []int64{0})},
		baseline: &tracking.DataSample{LastUpdateTime: minute(0), Data: data.NetInterfaceData{BytesIn: 0, BytesOut: 0}},
	}

	response, err := queryTraffic(context.Background(), repo, request(100, 1), time.Minute)

	if err != nil || math.Abs(value(response.Columns[0], 0)-1e6) > 1e-6 {
		t.Errorf("%v %+v", err, response.Columns)
	}
}

func TestQueryTraffic_RowsThatFillTheLimitAreReadAgainAsBucketsAndTheirRealTimesGiveTheRate(t *testing.T) {
	// Two buckets of 15 minutes. The last row of the first bucket was at 14:20 and of the second at 29:20: the rate is over the 15
	// minutes between them, whatever the buckets' own times are.
	buckets := []time.Time{minute(0), minute(15)}
	last := []time.Time{minute(14).Add(20 * time.Second), minute(29).Add(20 * time.Second)}
	repo := &trafficRepo{
		raw:      tracking.ResultOrError[tracking.Series]{Result: counters([]time.Time{minute(0), minute(1)}, nil, []int64{0, 1}, []int64{0, 1})},
		bucketed: tracking.ResultOrError[tracking.Series]{Result: counters(buckets, last, []int64{0, 112_500_000}, []int64{0, 0})},
	}

	response, err := queryTraffic(context.Background(), repo, request(2, 1), time.Minute)

	if err != nil {
		t.Fatal(err)
	}

	if len(repo.queries) != 2 || repo.queries[1].Bucket.IsZero() {
		t.Fatalf("a second, bucketed query: %+v", repo.queries)
	}

	for _, field := range repo.queries[1].Fields {
		if field.Aggregate != tracking.AggregateLast {
			t.Errorf("the last row of a bucket: %+v", field)
		}
	}

	// 112.5 MB in 15 minutes is 1 Mbps, 1,000,000 bits per second.
	if got := value(response.Columns[0], 1); math.Abs(got-1e6) > 1e-6 {
		t.Errorf("rate: %v", got)
	}

	if response.Times[1] != float64(minute(15).Unix()) {
		t.Errorf("a bucket is plotted at its start: %v", response.Times)
	}
}

func TestQueryTraffic_NoRepoNoDataOrTooManyRowsIsEmptyOrABadRequest(t *testing.T) {
	if response, err := queryTraffic(context.Background(), nil, request(100, 1), time.Minute); err != nil || len(response.Times) != 0 {
		t.Errorf("no repo: %v %+v", err, response)
	}

	repo := &trafficRepo{raw: tracking.ResultOrError[tracking.Series]{Error: tracking.ErrNoData}}

	if response, err := queryTraffic(context.Background(), repo, request(100, 1), time.Minute); err != nil || len(response.Times) != 0 {
		t.Errorf("no data: %v %+v", err, response)
	}

	repo = &trafficRepo{raw: tracking.ResultOrError[tracking.Series]{Error: tracking.ErrTooManyRows}}

	if _, err := queryTraffic(context.Background(), repo, request(100, 1), time.Minute); err == nil {
		t.Error("too many rows")
	}
}

func TestQueryInterfaceDaily_IsTheBytesOfEachDayAndADayWhoseNeighborIsMissingIsNotKnown(t *testing.T) {
	day1, day2, day3, day4 := minute(0), minute(24*60), minute(48*60), minute(72*60)
	// The last rows of the days, about a minute before the end of each; day 3 has no rows.
	series := tracking.Series{Times: []time.Time{day1, day2, day3, day4}, Columns: make([]tracking.SeriesColumn, 7)}
	counts := []any{int64(1000), int64(5000), nil, int64(9000)}

	for i := range series.Times {
		series.Columns[0].Values = append(series.Columns[0].Values, counts[i])
		series.Columns[1].Values = append(series.Columns[1].Values, counts[i])
		series.Columns[2].Values = append(series.Columns[2].Values, nil)
		series.Columns[3].Values = append(series.Columns[3].Values, nil)

		// No counter of the day is lower than its last, which is as high as the one before it: nothing started again.
		series.Columns[5].Values = append(series.Columns[5].Values, counts[i])
		series.Columns[6].Values = append(series.Columns[6].Values, counts[i])

		if counts[i] == nil {
			series.Columns[4].Values = append(series.Columns[4].Values, nil)
		} else {
			series.Columns[4].Values = append(series.Columns[4].Values, series.Times[i].Add(24*time.Hour-time.Minute))
		}
	}

	repo := &trafficRepo{
		bucketed: tracking.ResultOrError[tracking.Series]{Result: series},
		baseline: &tracking.DataSample{LastUpdateTime: day1.Add(-time.Minute), Data: data.NetInterfaceData{BytesIn: 200, BytesOut: 200}},
	}

	request := request(100, 96)
	response, err := queryInterfaceDaily(context.Background(), repo, request, time.Minute)

	if err != nil {
		t.Fatal(err)
	}

	if q := repo.queries[0]; !q.Bucket.CalendarDay || q.Bucket.TimeZone != "UTC" {
		t.Errorf("a calendar day in the zone of the request: %+v", q.Bucket)
	}

	in := response.Columns[0]

	if in.Name != "bytes_in" || in.Unit != "B" {
		t.Fatalf("%+v", in)
	}

	// Day 1 from the baseline, day 2 from day 1, day 3 has no rows, day 4 follows a day with none.
	for i, want := range []float64{800, 4000, math.NaN(), math.NaN()} {
		got := value(in, i)

		if math.IsNaN(want) != math.IsNaN(got) || (!math.IsNaN(want) && got != want) {
			t.Errorf("day %d: got %v, want %v", i+1, got, want)
		}
	}
}

func TestRegisterDataSources_TheInterfaceHasTheTrafficDailyAddressAndTotalsSources(t *testing.T) {
	container := newFakeContainer(t)
	instance := &plugin{container: container}

	instance.registerDataSources()

	got := container.dataSources[entities.NetworkInterfaceType]

	want := []string{entities.TrafficSource, entities.InterfaceDailySource, entities.IpChangesSource, entities.InterfaceTotalsSource}

	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] || got[2] != want[2] || got[3] != want[3] {
		t.Errorf("%v", got)
	}
}

func TestUnsigned_ReadsAStoredCounterAndNothingElse(t *testing.T) {
	for _, v := range []any{int64(5), int32(5), 5, float64(5)} {
		if got, ok := unsigned(v); !ok || got != 5 {
			t.Errorf("%T", v)
		}
	}

	if _, ok := unsigned(nil); ok {
		t.Error("nil is not a counter")
	}

	if _, ok := unsigned("5"); ok {
		t.Error("a string is not a counter")
	}
}

// dailySeries is the last and the lowest counters of each of the days, and the time of the last row of each, for counters of the
// bytes in and out that are the same.
func dailySeries(days []time.Time, last []int64, lowest []int64) tracking.Series {
	series := tracking.Series{Times: days, Columns: make([]tracking.SeriesColumn, 7)}

	for i := range days {
		for _, c := range []int{0, 1} {
			series.Columns[c].Values = append(series.Columns[c].Values, last[i])
		}

		series.Columns[2].Values = append(series.Columns[2].Values, nil)
		series.Columns[3].Values = append(series.Columns[3].Values, nil)
		series.Columns[4].Values = append(series.Columns[4].Values, days[i].Add(24*time.Hour-time.Minute))
		series.Columns[5].Values = append(series.Columns[5].Values, lowest[i])
		series.Columns[6].Values = append(series.Columns[6].Values, lowest[i])
	}

	return series
}

func TestQueryInterfaceDaily_ADayInWhichACounterStartedAgainIsAddedUpFromItsRowsAndTheOthersAreNot(t *testing.T) {
	const base = 10_000_000_000

	day1, day2, day3 := minute(0), minute(24*60), minute(48*60)
	// Day 2 ends at 700 after the counter started again, with 50 the lowest of it; day 3 follows normally from there.
	bucketed := dailySeries([]time.Time{day1, day2, day3}, []int64{base + 1000, 700, 5000}, []int64{base + 10, 50, 720})
	// The rows of day 2: 500 more, the counter starting again and counting 20 by noon, and 700 at the end.
	rows := []time.Time{day2.Add(time.Minute), day2.Add(12 * time.Hour), day2.Add(24*time.Hour - time.Minute)}
	repo := &trafficRepo{
		bucketed: tracking.ResultOrError[tracking.Series]{Result: bucketed},
		raw:      tracking.ResultOrError[tracking.Series]{Result: counters(rows, nil, []int64{base + 1500, 20, 700}, []int64{base + 1500, 20, 700})},
		baseline: &tracking.DataSample{LastUpdateTime: day1.Add(-time.Minute), Data: data.NetInterfaceData{BytesIn: base, BytesOut: base}},
	}

	response, err := queryInterfaceDaily(context.Background(), repo, request(100, 72), time.Minute)

	if err != nil {
		t.Fatal(err)
	}

	for i, want := range []float64{1000, 500 + 20 + 680, 4300} {
		if got := value(response.Columns[0], i); got != want || value(response.Columns[1], i) != want {
			t.Errorf("day %d: got %v and %v, want %v", i+1, got, value(response.Columns[1], i), want)
		}
	}

	// The bucketed query asked for the lowest counters, and only the day with a reset was read again, in rows.
	if len(repo.queries) != 2 || repo.queries[0].Bucket.IsZero() || len(repo.queries[0].Fields) != 7 {
		t.Fatalf("queries: %+v", repo.queries)
	}

	for _, field := range repo.queries[0].Fields[5:] {
		if field.Aggregate != tracking.AggregateMin {
			t.Errorf("the lowest: %+v", field)
		}
	}

	if raw := repo.queries[1]; !raw.Bucket.IsZero() || !raw.From.Equal(day2) || !raw.To.Before(day3) || !raw.To.After(day2.Add(23*time.Hour)) {
		t.Errorf("the rows of day 2: %+v", raw)
	}
}

func TestQueryInterfaceDaily_ADayThatCannotBeAddedUpIsNotKnownAndNotLow(t *testing.T) {
	const base = 10_000_000_000

	day1, day2 := minute(0), minute(24*60)
	bucketed := dailySeries([]time.Time{day1, day2}, []int64{base + 1000, 700}, []int64{base + 10, 50})
	baseline := &tracking.DataSample{LastUpdateTime: day1.Add(-time.Minute), Data: data.NetInterfaceData{BytesIn: base, BytesOut: base}}

	for name, raw := range map[string]tracking.ResultOrError[tracking.Series]{
		"too many rows": {Result: tracking.Series{Truncated: true}},
		"a failure":     {Error: tracking.ErrTooManyRows},
	} {
		repo := &trafficRepo{bucketed: tracking.ResultOrError[tracking.Series]{Result: bucketed}, raw: raw, baseline: baseline}

		response, err := queryInterfaceDaily(context.Background(), repo, request(100, 48), time.Minute)

		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}

		if got := value(response.Columns[0], 0); got != 1000 {
			t.Errorf("%s: the day before is as it was: %v", name, got)
		}

		if got := value(response.Columns[0], 1); !math.IsNaN(got) {
			t.Errorf("%s: a day that could not be added up is not known, and not %v", name, got)
		}
	}
}

func TestCounterStartedAgain_IsAHostRestartOrALowestCounterBelowTheLastOneBefore(t *testing.T) {
	previous := traffic.Sample{BytesIn: 1000, BytesOut: 1000}
	known := func(in uint64, out uint64) []lowestCounters { return []lowestCounters{{in: in, out: out, known: true}} }

	for name, c := range map[string]struct {
		step   traffic.Step
		lowest []lowestCounters
		want   bool
	}{
		"nothing started again":    {traffic.Step{}, known(1000, 1000), false},
		"the host restarted":       {traffic.Step{Delta: traffic.Delta{Restarted: true}}, known(1000, 1000), true},
		"bytes in went back":       {traffic.Step{}, known(10, 2000), true},
		"bytes out went back":      {traffic.Step{}, known(2000, 10), true},
		"the lowest are not known": {traffic.Step{}, []lowestCounters{{}}, false},
		"no lowest at all":         {traffic.Step{}, nil, false},
	} {
		if got := counterStartedAgain(c.step, c.lowest, 0, previous); got != c.want {
			t.Errorf("%s: got %v, want %v", name, got, c.want)
		}
	}
}

func TestQueryInterfaceDaily_ARowThatWasReadAsItsLowestBitsIsNotATrafficOfTheDayAndNeitherIsTheClimbBack(t *testing.T) {
	const base = 140_000_000_000

	day1, day2, day3 := minute(0), minute(24*60), minute(48*60)
	// The lowest counter of day 2 is the bad reading, which looks like a reset and has the day added up from its rows.
	bucketed := dailySeries([]time.Time{day1, day2, day3}, []int64{base + 1000, base + 3000, base + 4000}, []int64{base, 2_800_000_000, base + 3500})
	rows := []time.Time{day2.Add(time.Minute), day2.Add(2 * time.Minute), day2.Add(3 * time.Minute), day2.Add(24*time.Hour - time.Minute)}
	repo := &trafficRepo{
		bucketed: tracking.ResultOrError[tracking.Series]{Result: bucketed},
		raw: tracking.ResultOrError[tracking.Series]{Result: counters(rows, nil,
			[]int64{base + 1500, 2_800_000_000, base + 1600, base + 3000}, []int64{base + 1500, 2_700_000_000, base + 1600, base + 3000})},
		baseline: &tracking.DataSample{LastUpdateTime: day1.Add(-time.Minute), Data: data.NetInterfaceData{BytesIn: base, BytesOut: base}},
	}

	response, err := queryInterfaceDaily(context.Background(), repo, request(100, 72), time.Minute)

	if err != nil {
		t.Fatal(err)
	}

	for i, want := range []float64{1000, 2000, 1000} {
		if got := value(response.Columns[0], i); got != want {
			t.Errorf("day %d: got %v, want %v", i+1, got, want)
		}
	}
}
