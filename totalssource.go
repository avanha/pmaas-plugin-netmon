package netmon

import (
	"context"
	"time"

	"github.com/avanha/pmaas-plugin-netmon/data"
	"github.com/avanha/pmaas-plugin-netmon/internal/traffic"
	"github.com/avanha/pmaas-spi"
	"github.com/avanha/pmaas-spi/datasource"
	"github.com/avanha/pmaas-spi/timeline"
	"github.com/avanha/pmaas-spi/tracking"
)

// The counters that add up over a period, in the order they are read and answered in.
const (
	counterBytesIn = iota
	counterBytesOut
	counterErrorsIn
	counterErrorsOut
	counterDiscardsIn
	counterDiscardsOut
	counterCount
)

// counterNames are the columns of the answer of the totals source, for each counter.
var counterNames = [counterCount]string{"bytes_in", "bytes_out", "errors_in", "errors_out", "discards_in", "discards_out"}

// totalFields are the stored fields a total is found from: the counters, then what tells a restart and a plausible rate, and the time of
// the row, which a bucket is read by the last of.
var totalFields = []string{"BytesIn", "BytesOut", "ErrorsIn", "ErrorsOut", "DiscardsIn", "DiscardsOut", "HostUptimeSeconds", "Speed", "LastUpdateTime"}

// The most buckets a total reads, and the narrowest a bucket is.
const (
	totalMaxBuckets  = 1500
	totalMinBucket   = 15 * time.Minute
	totalMaxRowsRead = 20000
)

func (p *plugin) interfaceTotalsDataSource(entityId string, request spi.DataRequest) <-chan spi.DataResult {
	return p.startInterfaceQuery(entityId, request, func(ctx context.Context, repo tracking.TrackableHistoryRepo, _ time.Duration) (spi.DataResponse, error) {
		return queryTotals(ctx, repo, request, time.Now())
	})
}

// counterSample is what a poll of an interface saw of the counters that add up.
type counterSample struct {
	time     time.Time
	uptime   uint64
	speed    uint64
	counters [counterCount]uint64
}

func (s counterSample) traffic() traffic.Sample {
	return traffic.Sample{
		Time: s.time, HostUptimeSeconds: s.uptime, BytesIn: s.counters[counterBytesIn], BytesOut: s.counters[counterBytesOut], SpeedBps: s.speed}
}

// increase is what each counter went up by between two samples. The bytes are found by the delta rule (a wrap, a restart, a rate the
// link could not carry), and so are known when it says they are; the others are counted from zero when the counter went backwards or the
// host restarted. ok is false if the samples cannot be compared.
func increase(previous counterSample, current counterSample) (increase [counterCount]uint64, ok bool) {
	delta := traffic.Between(previous.traffic(), current.traffic())

	if !delta.Valid {
		return increase, false
	}

	increase[counterBytesIn], increase[counterBytesOut] = delta.BytesIn, delta.BytesOut

	for i := counterErrorsIn; i < counterCount; i++ {
		if delta.Restarted || current.counters[i] < previous.counters[i] {
			increase[i] = current.counters[i]
		} else {
			increase[i] = current.counters[i] - previous.counters[i]
		}
	}

	return increase, true
}

// sumPairs adds up what each sample added to the one before it, from the first, which is the baseline. A pair that cannot be compared
// adds nothing. Time with no rows between two samples is not skipped: the counters kept counting, and the pair has what moved in it.
func sumPairs(baseline counterSample, samples []counterSample) (total [counterCount]uint64, ok bool) {
	previous := baseline

	for i, sample := range samples {
		// A row that is a bad reading between two good ones is not counted, and nor is the climb back from it (see traffic.IsGlitch).
		if i+1 < len(samples) && traffic.IsGlitch(previous.traffic(), sample.traffic(), samples[i+1].traffic()) {
			continue
		}

		if step, valid := increase(previous, sample); valid {
			for i := range total {
				total[i] += step[i]
			}

			ok = true
		}

		previous = sample
	}

	return total, ok
}

// queryTotals is what the interface received and sent, and its errors and discards, over the range, as one row at its end. It is the
// counters' increase between the last row of each bucket of the range and the one before it, from the newest row before the range. A
// bucket in which a counter went below the last one of the bucket before (a restart, or a reset) is added up from its rows instead,
// since the end of it would count only what came after. Traffic is counted while the server was not recording too, since the counters
// went on counting: the chart shows it as a gap, as it cannot say when it moved, and a total can.
func queryTotals(ctx context.Context, repo tracking.TrackableHistoryRepo, request spi.DataRequest, now time.Time) (spi.DataResponse, error) {
	if repo == nil {
		return spi.DataResponse{}, nil
	}

	end := request.To

	if end.IsZero() || end.After(now) {
		end = now
	}

	if !end.After(request.From) {
		return spi.DataResponse{}, nil
	}

	width := totalBucketWidth(end.Sub(request.From))
	last, lowest, err := readCounterBuckets(ctx, repo, request.From, end, width)

	if err = timeline.QueryError(err); err != nil || len(last) == 0 {
		return spi.DataResponse{}, err
	}

	previous, havePrevious := baselineCounters(ctx, repo, request.From)

	var total [counterCount]uint64

	found := false

	for i, item := range last {
		if !item.present {
			continue
		}

		if !havePrevious {
			// With nothing before the range, the first sample is where counting begins.
			previous, havePrevious = item.sample, true

			continue
		}

		if startedAgain(previous, lowest[i]) {
			rowsFrom := item.start

			if rowsFrom.Before(request.From) {
				rowsFrom = request.From
			}

			rows, err := readCounterRows(ctx, repo, rowsFrom, minTime(item.start.Add(width-time.Nanosecond), end))

			if ctx.Err() != nil {
				return spi.DataResponse{}, ctx.Err()
			}

			// A bucket that cannot be added up is left out, which is better than a number that is known to be low.
			if err == nil {
				if sum, ok := sumPairs(previous, rows); ok {
					addCounters(&total, sum)

					found = true
				}
			}

			previous = item.sample

			continue
		}

		if step, ok := increase(previous, item.sample); ok {
			addCounters(&total, step)

			found = true
		}

		previous = item.sample
	}

	if !found {
		return spi.DataResponse{}, nil
	}

	values := make([]datasource.Scalar, counterCount)

	for i, name := range counterNames {
		values[i] = datasource.Scalar{Name: name, Value: float64(total[i])}

		if i == counterBytesIn || i == counterBytesOut {
			values[i].Unit = "B"
		}
	}

	return datasource.RowResponse(end, values), nil
}

func addCounters(total *[counterCount]uint64, step [counterCount]uint64) {
	for i := range total {
		total[i] += step[i]
	}
}

// totalBucketWidth is how wide a bucket is for a range: as narrow as it can be without more than totalMaxBuckets, to the minute, so
// that a bucket that has to be read again as rows has few.
func totalBucketWidth(span time.Duration) time.Duration {
	width := span / totalMaxBuckets

	if width < totalMinBucket {
		return totalMinBucket
	}

	return (width + time.Minute - 1).Truncate(time.Minute)
}

// bucketSample is the last row of a bucket, which is none if the bucket had no rows.
type bucketSample struct {
	start   time.Time
	sample  counterSample
	present bool
}

// readCounterBuckets reads the last row of each bucket of the range, and the lowest of each counter in it.
func readCounterBuckets(
	ctx context.Context, repo tracking.TrackableHistoryRepo, from time.Time, to time.Time, width time.Duration) (
	[]bucketSample, [][counterCount]uint64, error) {
	fields := make([]tracking.SeriesField, 0, len(totalFields)+counterCount)

	for _, name := range totalFields {
		fields = append(fields, tracking.SeriesField{Field: name, Aggregate: tracking.AggregateLast})
	}

	for _, name := range totalFields[:counterCount] {
		fields = append(fields, tracking.SeriesField{Field: name, Aggregate: tracking.AggregateMin})
	}

	result := repo.Range(ctx, tracking.RangeQuery{From: from, To: to, Fields: fields, Bucket: tracking.Bucket{Width: width}, Limit: totalMaxRowsRead})

	if result.Error != nil {
		return nil, nil, result.Error
	}

	series := result.Result

	if series.Truncated || len(series.Columns) < len(fields) {
		return nil, nil, nil
	}

	last := make([]bucketSample, len(series.Times))
	lowest := make([][counterCount]uint64, len(series.Times))

	for i, start := range series.Times {
		sample, ok := counterSampleAt(series, i, start)

		if !ok {
			continue
		}

		last[i] = bucketSample{start: start, sample: sample, present: true}

		for k := 0; k < counterCount; k++ {
			lowest[i][k], _ = unsigned(series.Columns[len(totalFields)+k].Values[i])
		}
	}

	return last, lowest, nil
}

// counterSampleAt is the sample of row i of a series read for totalFields. A row that has no counters is none.
func counterSampleAt(series tracking.Series, i int, rowTime time.Time) (counterSample, bool) {
	sample := counterSample{time: rowTime}

	for k := 0; k < counterCount; k++ {
		value, ok := unsigned(series.Columns[k].Values[i])

		if !ok {
			return counterSample{}, false
		}

		sample.counters[k] = value
	}

	sample.uptime, _ = unsigned(series.Columns[counterCount].Values[i])
	sample.speed, _ = unsigned(series.Columns[counterCount+1].Values[i])

	// The time of the last row of a bucket is not the time of the bucket.
	if stored, ok := series.Columns[counterCount+2].Values[i].(time.Time); ok {
		sample.time = stored
	}

	return sample, true
}

// readCounterRows reads the rows of a stretch as they are stored. A stretch with more than can be read is an error.
func readCounterRows(ctx context.Context, repo tracking.TrackableHistoryRepo, from time.Time, to time.Time) ([]counterSample, error) {
	fields := make([]tracking.SeriesField, len(totalFields))

	for i, name := range totalFields {
		fields[i] = tracking.SeriesField{Field: name}
	}

	result := repo.Range(ctx, tracking.RangeQuery{From: from, To: to, Fields: fields, Limit: totalMaxRowsRead})

	if result.Error != nil {
		return nil, result.Error
	}

	series := result.Result

	if series.Truncated {
		return nil, tracking.ErrTooManyRows
	}

	if len(series.Columns) < len(fields) {
		return nil, nil
	}

	var samples []counterSample

	for i, rowTime := range series.Times {
		if sample, ok := counterSampleAt(series, i, rowTime); ok {
			samples = append(samples, sample)
		}
	}

	return samples, nil
}

// startedAgain is whether a counter in a bucket went below the last one of the bucket before it. A counter only goes up unless it
// started again, so this finds a restart or a reset whether or not the host's uptime was stored.
func startedAgain(previous counterSample, lowest [counterCount]uint64) bool {
	for i := range lowest {
		if lowest[i] < previous.counters[i] {
			return true
		}
	}

	return false
}

// baselineCounters is the newest sample at or before the time, or none.
func baselineCounters(ctx context.Context, repo tracking.TrackableHistoryRepo, at time.Time) (counterSample, bool) {
	sample := repo.SampleAsOf(ctx, at)

	if sample.Error != nil {
		return counterSample{}, false
	}

	stored, ok := sample.Result.Data.(data.NetInterfaceData)

	if !ok || sample.Result.LastUpdateTime.IsZero() {
		return counterSample{}, false
	}

	return counterSample{
		time: sample.Result.LastUpdateTime, uptime: stored.HostUptimeSeconds, speed: stored.Speed,
		counters: [counterCount]uint64{stored.BytesIn, stored.BytesOut, stored.ErrorsIn, stored.ErrorsOut, stored.DiscardsIn, stored.DiscardsOut},
	}, true
}
