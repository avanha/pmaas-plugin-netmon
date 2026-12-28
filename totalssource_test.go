package netmon

import (
	"context"
	"testing"
	"time"

	"github.com/avanha/pmaas-plugin-netmon/data"
	"github.com/avanha/pmaas-spi"
	"github.com/avanha/pmaas-spi/tracking"
)

// counterRow is the counters of a row, in the order of the counters: bytes in and out, errors in and out, discards in and out.
type counterRow [counterCount]int64

// totalSeries is the rows of a read for the total fields, with the time of each. A bucketed read also has the lowest of each counter.
func totalSeries(times []time.Time, rows []counterRow, lowest []counterRow) tracking.Series {
	columns := len(totalFields)

	if lowest != nil {
		columns += counterCount
	}

	series := tracking.Series{Times: times, Columns: make([]tracking.SeriesColumn, columns)}

	for i := range times {
		for k := 0; k < counterCount; k++ {
			series.Columns[k].Values = append(series.Columns[k].Values, rows[i][k])
		}

		series.Columns[counterCount].Values = append(series.Columns[counterCount].Values, nil)
		series.Columns[counterCount+1].Values = append(series.Columns[counterCount+1].Values, nil)
		series.Columns[counterCount+2].Values = append(series.Columns[counterCount+2].Values, times[i])

		for k := 0; lowest != nil && k < counterCount; k++ {
			series.Columns[len(totalFields)+k].Values = append(series.Columns[len(totalFields)+k].Values, lowest[i][k])
		}
	}

	return series
}

func totalsBaseline(at time.Time, row counterRow) *tracking.DataSample {
	return &tracking.DataSample{LastUpdateTime: at, Data: data.NetInterfaceData{
		BytesIn: uint64(row[0]), BytesOut: uint64(row[1]), ErrorsIn: uint64(row[2]), ErrorsOut: uint64(row[3]),
		DiscardsIn: uint64(row[4]), DiscardsOut: uint64(row[5]),
	}}
}

func totalOf(response spi.DataResponse, name string) float64 {
	if v := column(response, name); v != nil {
		return *v
	}

	return -1
}

func totalsRequest(minutes int) spi.DataRequest {
	return spi.DataRequest{From: minute(0), To: minute(minutes), MaxPoints: 500, Location: time.UTC}
}

func TestQueryTotals_AddsWhatTheCountersWentUpByFromTheSampleBeforeTheRange(t *testing.T) {
	// Counters of a 64-bit size, as the real ones are. Buckets of 15 minutes (the narrowest), the last row of each at its end.
	const big = 10_000_000_000

	times := []time.Time{minute(0), minute(15), minute(30)}
	rows := []counterRow{{big + 1000, big + 100, 5, 1, 0, 2}, {big + 3000, big + 400, 7, 1, 1, 2}, {big + 6000, big + 900, 7, 4, 1, 5}}
	lows := []counterRow{{big + 900, big + 90, 5, 1, 0, 2}, {big + 1100, big + 110, 5, 1, 0, 2}, {big + 3100, big + 410, 7, 1, 1, 2}}
	repo := &trafficRepo{
		bucketed: tracking.ResultOrError[tracking.Series]{Result: totalSeries(times, rows, lows)},
		baseline: totalsBaseline(minute(-1), counterRow{big, big, 3, 0, 0, 1}),
	}

	response, err := queryTotals(context.Background(), repo, totalsRequest(45), minute(1000))

	if err != nil {
		t.Fatal(err)
	}

	for name, want := range map[string]float64{
		"bytes_in": 6000, "bytes_out": 900, "errors_in": 4, "errors_out": 4, "discards_in": 1, "discards_out": 4} {
		if got := totalOf(response, name); got != want {
			t.Errorf("%s: got %v, want %v", name, got, want)
		}
	}

	if len(response.Times) != 1 || response.Times[0] != float64(minute(45).Unix()) {
		t.Errorf("one row, at the end of the range: %v", response.Times)
	}

	for _, c := range response.Columns {
		if (c.Name == "bytes_in" || c.Name == "bytes_out") != (c.Unit == "B") {
			t.Errorf("only the bytes have a unit: %+v", c)
		}
	}

	if len(repo.queries) != 1 || repo.queries[0].Bucket.Width != 15*time.Minute {
		t.Errorf("one read, in buckets: %+v", repo.queries)
	}
}

func TestQueryTotals_ABucketInWhichACounterStartedAgainIsAddedUpFromItsRows(t *testing.T) {
	const big = 10_000_000_000

	// The second bucket ends at 700 after the counter started again, with 50 the lowest: its end alone would count only 700.
	times := []time.Time{minute(0), minute(15), minute(30)}
	rows := []counterRow{{big + 1000, big, 0, 0, 0, 0}, {700, big, 0, 0, 0, 0}, {900, big, 0, 0, 0, 0}}
	lows := []counterRow{{big + 900, big, 0, 0, 0, 0}, {50, big, 0, 0, 0, 0}, {720, big, 0, 0, 0, 0}}
	// The rows of the second bucket: 500 more, then the counter starting again and counting 20, then 700.
	rawTimes := []time.Time{minute(16), minute(22), minute(29)}
	raw := []counterRow{{big + 1500, big, 0, 0, 0, 0}, {20, big, 0, 0, 0, 0}, {700, big, 0, 0, 0, 0}}
	repo := &trafficRepo{
		bucketed: tracking.ResultOrError[tracking.Series]{Result: totalSeries(times, rows, lows)},
		raw:      tracking.ResultOrError[tracking.Series]{Result: totalSeries(rawTimes, raw, nil)},
		baseline: totalsBaseline(minute(-1), counterRow{big, big, 0, 0, 0, 0}),
	}

	response, err := queryTotals(context.Background(), repo, totalsRequest(45), minute(1000))

	if err != nil {
		t.Fatal(err)
	}

	// 1000 in the first bucket, then 500 + 20 + 680 in the second, and 200 in the third.
	if got := totalOf(response, "bytes_in"); got != 1000+500+20+680+200 {
		t.Errorf("bytes in: %v", got)
	}

	if len(repo.queries) != 2 || !repo.queries[1].Bucket.IsZero() || !repo.queries[1].From.Equal(minute(15)) || !repo.queries[1].To.Before(minute(30)) {
		t.Errorf("only the bucket with a reset is read again, as rows: %+v", repo.queries)
	}
}

func TestQueryTotals_WithNothingBeforeTheRangeTheFirstSampleIsWhereCountingBeginsAndTheGapIsCounted(t *testing.T) {
	const big = 10_000_000_000

	// Nothing before the range. Nothing in the second bucket, and what moved in it is counted in the third.
	times := []time.Time{minute(0), minute(30)}
	rows := []counterRow{{big + 100, big, 0, 0, 0, 0}, {big + 1100, big, 2, 0, 0, 0}}
	lows := []counterRow{{big + 100, big, 0, 0, 0, 0}, {big + 600, big, 0, 0, 0, 0}}
	repo := &trafficRepo{bucketed: tracking.ResultOrError[tracking.Series]{Result: totalSeries(times, rows, lows)}}

	response, err := queryTotals(context.Background(), repo, totalsRequest(45), minute(1000))

	if err != nil || totalOf(response, "bytes_in") != 1000 || totalOf(response, "errors_in") != 2 {
		t.Errorf("%v %+v", err, response)
	}
}

func TestQueryTotals_ABucketThatCannotBeAddedUpIsLeftOutAndNothingToAddIsEmpty(t *testing.T) {
	const big = 10_000_000_000

	times := []time.Time{minute(0), minute(15)}
	rows := []counterRow{{big + 100, big, 0, 0, 0, 0}, {50, big, 0, 0, 0, 0}}
	lows := []counterRow{{big + 100, big, 0, 0, 0, 0}, {10, big, 0, 0, 0, 0}}

	for name, raw := range map[string]tracking.ResultOrError[tracking.Series]{
		"too many rows": {Result: tracking.Series{Truncated: true}},
		"a failure":     {Error: tracking.ErrTooManyRows},
	} {
		repo := &trafficRepo{
			bucketed: tracking.ResultOrError[tracking.Series]{Result: totalSeries(times, rows, lows)}, raw: raw,
			baseline: totalsBaseline(minute(-1), counterRow{big, big, 0, 0, 0, 0}),
		}

		response, err := queryTotals(context.Background(), repo, totalsRequest(30), minute(1000))

		if err != nil || totalOf(response, "bytes_in") != 100 {
			t.Errorf("%s: only the bucket before is in the total: %v %+v", name, err, response)
		}
	}

	if response, err := queryTotals(context.Background(), nil, totalsRequest(30), minute(1000)); err != nil || len(response.Times) != 0 {
		t.Errorf("no repo: %v %+v", err, response)
	}

	empty := &trafficRepo{bucketed: tracking.ResultOrError[tracking.Series]{Error: tracking.ErrNoData}}

	if response, err := queryTotals(context.Background(), empty, totalsRequest(30), minute(1000)); err != nil || len(response.Times) != 0 {
		t.Errorf("no data: %v %+v", err, response)
	}
}

func TestTotalBucketWidth_IsAsNarrowAsItCanBeWithinTheMostBuckets(t *testing.T) {
	if got := totalBucketWidth(2 * time.Hour); got != 15*time.Minute {
		t.Errorf("a short range has the narrowest: %v", got)
	}

	// 30 days in at most 1500 buckets is 28.8 minutes, rounded up to the minute.
	if got := totalBucketWidth(30 * 24 * time.Hour); got != 29*time.Minute {
		t.Errorf("%v", got)
	}
}

func TestQueryTotals_ARowReadAsItsLowestBitsIsNotCountedAndNeitherIsTheClimbBack(t *testing.T) {
	const big = 140_000_000_000

	times := []time.Time{minute(0), minute(15)}
	rows := []counterRow{{big + 1000, big + 1000, 0, 0, 0, 0}, {big + 3000, big + 3000, 0, 0, 0, 0}}
	// The lowest of the second bucket is the bad reading, which looks like a reset.
	lows := []counterRow{{big + 900, big + 900, 0, 0, 0, 0}, {2_800_000_000, 2_700_000_000, 0, 0, 0, 0}}
	rawTimes := []time.Time{minute(16), minute(17), minute(18), minute(29)}
	raw := []counterRow{{big + 1500, big + 1500, 0, 0, 0, 0}, {2_800_000_000, 2_700_000_000, 0, 0, 0, 0}, {big + 1600, big + 1600, 0, 0, 0, 0}, {big + 3000, big + 3000, 0, 0, 0, 0}}
	repo := &trafficRepo{
		bucketed: tracking.ResultOrError[tracking.Series]{Result: totalSeries(times, rows, lows)},
		raw:      tracking.ResultOrError[tracking.Series]{Result: totalSeries(rawTimes, raw, nil)},
		baseline: totalsBaseline(minute(-1), counterRow{big, big, 0, 0, 0, 0}),
	}

	response, err := queryTotals(context.Background(), repo, totalsRequest(30), minute(1000))

	if err != nil {
		t.Fatal(err)
	}

	if got := totalOf(response, "bytes_in"); got != 3000 {
		t.Errorf("bytes in: %v, want 3000", got)
	}
}
