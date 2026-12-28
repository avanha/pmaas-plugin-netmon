package netmon

import (
	"context"
	"math"
	"time"

	"github.com/avanha/pmaas-plugin-netmon/data"
	"github.com/avanha/pmaas-plugin-netmon/internal/netinterface"
	"github.com/avanha/pmaas-plugin-netmon/internal/traffic"
	"github.com/avanha/pmaas-spi"
	"github.com/avanha/pmaas-spi/datasource"
	"github.com/avanha/pmaas-spi/timeline"
	"github.com/avanha/pmaas-spi/tracking"
)

// trafficFields are the stored fields that give the traffic between samples. The last of them is the time of the row, which a bucket
// of rows is read by the last of, so that the time between the samples of two buckets is the real one.
var trafficFields = []string{"BytesIn", "BytesOut", "HostUptimeSeconds", "Speed", "LastUpdateTime"}

// findInterface finds the interface with the PMAAS id among the interfaces of the hosts. It runs on the plugin goroutine.
func (p *plugin) findInterface(pmaasEntityId string) (*netinterface.NetInterface, bool) {
	for _, hostInstance := range p.hosts {
		for _, netInterface := range hostInstance.NetInterfaces() {
			if netInterface.PmaasEntityId() == pmaasEntityId {
				return netInterface, true
			}
		}
	}

	return nil, false
}

// startInterfaceQuery finds the interface and its repo, and starts a query on them with the interval it is polled at.
func (p *plugin) startInterfaceQuery(
	entityId string, request spi.DataRequest,
	run func(ctx context.Context, repo tracking.TrackableHistoryRepo, poll time.Duration) (spi.DataResponse, error)) <-chan spi.DataResult {
	netInterface, found := p.findInterface(entityId)

	if !found || p.stopping() {
		return datasource.Failed(spi.ErrDataNotFound)
	}

	repo := netInterface.HistoryRepo()
	poll := time.Duration(netInterface.TrackingConfig().PollIntervalSeconds) * time.Second

	return p.startQuery(request, func(ctx context.Context) (spi.DataResponse, error) {
		return run(ctx, repo, poll)
	})
}

func (p *plugin) trafficDataSource(entityId string, request spi.DataRequest) <-chan spi.DataResult {
	return p.startInterfaceQuery(entityId, request, func(ctx context.Context, repo tracking.TrackableHistoryRepo, poll time.Duration) (spi.DataResponse, error) {
		return queryTraffic(ctx, repo, request, poll)
	})
}

func (p *plugin) interfaceDailyDataSource(entityId string, request spi.DataRequest) <-chan spi.DataResult {
	return p.startInterfaceQuery(entityId, request, func(ctx context.Context, repo tracking.TrackableHistoryRepo, poll time.Duration) (spi.DataResponse, error) {
		return queryInterfaceDaily(ctx, repo, request, poll)
	})
}

// seriesItems are the samples of a series read for the traffic fields, in order, with the time each is plotted at: the time of its
// row, or the start of its bucket.
type seriesItems struct {
	plotTimes []time.Time
	items     []traffic.Item
	truncated bool

	// lowest are the lowest counters of each bucket, when they were asked for (see readItems): a counter is never lower than the
	// one before it unless it started again.
	lowest []lowestCounters
}

// lowestCounters are the lowest values of the counters in a bucket, which are known if the bucket had rows.
type lowestCounters struct {
	in    uint64
	out   uint64
	known bool
}

// readItems reads the traffic fields of the range, as the rows are stored if the bucket is the zero one, and otherwise as the last row
// of each bucket. withLowest adds the lowest of each counter in a bucket, which needs a bucket.
func readItems(
	ctx context.Context, repo tracking.TrackableHistoryRepo, request spi.DataRequest, bucket tracking.Bucket,
	withLowest bool) (seriesItems, error) {
	fields := make([]tracking.SeriesField, len(trafficFields), len(trafficFields)+2)

	for i, name := range trafficFields {
		fields[i] = tracking.SeriesField{Field: name}

		if !bucket.IsZero() {
			fields[i].Aggregate = tracking.AggregateLast
		}
	}

	if withLowest && !bucket.IsZero() {
		fields = append(fields, tracking.SeriesField{Field: "BytesIn", Aggregate: tracking.AggregateMin},
			tracking.SeriesField{Field: "BytesOut", Aggregate: tracking.AggregateMin})
	} else {
		withLowest = false
	}

	query := tracking.RangeQuery{From: request.From, To: request.To, Fields: fields, Bucket: bucket}

	if bucket.IsZero() {
		query.Limit = request.MaxPoints
	}

	result := repo.Range(ctx, query)

	if result.Error != nil {
		return seriesItems{}, result.Error
	}

	series := result.Result
	read := seriesItems{plotTimes: series.Times, items: make([]traffic.Item, len(series.Times)), truncated: series.Truncated}

	if len(series.Columns) < len(fields) {
		return read, nil
	}

	if withLowest {
		read.lowest = make([]lowestCounters, len(series.Times))
	}

	for i, rowTime := range series.Times {
		in, okIn := unsigned(series.Columns[0].Values[i])
		out, okOut := unsigned(series.Columns[1].Values[i])

		if !okIn || !okOut {
			continue
		}

		sampleTime := rowTime

		// The time of the last row of a bucket is not the time of the bucket.
		if stored, ok := series.Columns[4].Values[i].(time.Time); ok {
			sampleTime = stored
		}

		uptime, _ := unsigned(series.Columns[2].Values[i])
		speed, _ := unsigned(series.Columns[3].Values[i])

		read.items[i] = traffic.Item{Present: true, Sample: traffic.Sample{
			Time: sampleTime, HostUptimeSeconds: uptime, BytesIn: in, BytesOut: out, SpeedBps: speed}}

		if withLowest {
			lowIn, okLowIn := unsigned(series.Columns[len(trafficFields)].Values[i])
			lowOut, okLowOut := unsigned(series.Columns[len(trafficFields)+1].Values[i])
			read.lowest[i] = lowestCounters{in: lowIn, out: lowOut, known: okLowIn && okLowOut}
		}
	}

	// A row that is a bad reading between two good ones (see traffic.IsGlitch) is not traffic, and nor is the climb back from it.
	read.items = traffic.MarkGlitches(read.items)

	return read, nil
}

// unsigned is a stored counter as it was before it was stored, in a column of signed integers.
func unsigned(value any) (uint64, bool) {
	switch v := value.(type) {
	case int64:
		return uint64(v), true
	case int32:
		return uint64(v), true
	case int:
		return uint64(v), true
	case float64:
		return uint64(v), true
	default:
		return 0, false
	}
}

// baselineSample is the newest sample at or before the time, which the first item of a series is compared with, or nil if there is
// none.
func baselineSample(ctx context.Context, repo tracking.TrackableHistoryRepo, at time.Time) *traffic.Sample {
	sample := repo.SampleAsOf(ctx, at)

	if sample.Error != nil {
		return nil
	}

	stored, ok := sample.Result.Data.(data.NetInterfaceData)

	if !ok || sample.Result.LastUpdateTime.IsZero() {
		return nil
	}

	return &traffic.Sample{
		Time: sample.Result.LastUpdateTime, HostUptimeSeconds: stored.HostUptimeSeconds,
		BytesIn: stored.BytesIn, BytesOut: stored.BytesOut, SpeedBps: stored.Speed,
	}
}

// queryTraffic is the rate in and out over the range, in megabits per second: between each row and the one before it if the rows are no
// more than the requester can use, and otherwise between the last rows of each bucket (see traffic.Steps). A time in which the rate is
// not known, such as when nothing was heard from the host, is a gap and not zero.
func queryTraffic(
	ctx context.Context, repo tracking.TrackableHistoryRepo, request spi.DataRequest, poll time.Duration) (spi.DataResponse, error) {
	if repo == nil {
		return spi.DataResponse{}, nil
	}

	read, err := readItems(ctx, repo, request, tracking.Bucket{}, false)
	maxGap := 3 * poll

	// Rows that fill the limit are taken as cut off, as for every series source.
	if err == nil && (read.truncated || len(read.items) >= request.MaxPoints) {
		bucket := datasource.BucketFor(request)
		read, err = readItems(ctx, repo, request, bucket, false)
		maxGap = bucketWidth(bucket) + 2*poll
	}

	if err = timeline.QueryError(err); err != nil || len(read.items) == 0 {
		return spi.DataResponse{}, err
	}

	steps := traffic.Steps(read.items, baselineSample(ctx, repo, request.From), maxGap)
	in := make([]float64, len(steps))
	out := make([]float64, len(steps))
	times := make([]float64, len(steps))

	for i, step := range steps {
		times[i] = datasource.EpochSeconds(read.plotTimes[i])
		in[i], out[i] = math.NaN(), math.NaN()

		if step.Known {
			in[i] = traffic.BitsPerSecond(step.Delta.BytesIn, step.Elapsed)
			out[i] = traffic.BitsPerSecond(step.Delta.BytesOut, step.Elapsed)
		}
	}

	return spi.DataResponse{Times: times, Columns: []spi.DataColumn{
		{Name: "rate_in", Unit: "bps", Values: spi.Values(in)},
		{Name: "rate_out", Unit: "bps", Values: spi.Values(out)},
	}}, nil
}

// queryInterfaceDaily is a row for each calendar day of the range, in the zone of the request or each 24 hours if the zone has no name
// a database can use, with the bytes received and sent. A day is the traffic between the last row of the day before and the last row
// of the day; a day whose neighbors are missing is not known. A day in which a counter started again (the host or the interface
// restarted) would count only what came after, so it is found from the lowest counter of the day being below the last one of the day
// before, and then added up from its rows (see dayTotal).
func queryInterfaceDaily(
	ctx context.Context, repo tracking.TrackableHistoryRepo, request spi.DataRequest, poll time.Duration) (spi.DataResponse, error) {
	if repo == nil {
		return spi.DataResponse{}, nil
	}

	bucket := tracking.Bucket{Width: 24 * time.Hour}

	if request.Location != nil && request.Location != time.Local && request.Location.String() != "Local" {
		bucket = tracking.Bucket{CalendarDay: true, TimeZone: request.Location.String()}
	}

	read, err := readItems(ctx, repo, request, bucket, true)

	if err = timeline.QueryError(err); err != nil || len(read.items) == 0 {
		return spi.DataResponse{}, err
	}

	baseline := baselineSample(ctx, repo, request.From)
	steps := traffic.Steps(read.items, baseline, bucketWidth(bucket)+2*poll)
	in := make([]float64, len(steps))
	out := make([]float64, len(steps))
	times := make([]float64, len(steps))

	for i, step := range steps {
		times[i] = datasource.EpochSeconds(read.plotTimes[i])
		in[i], out[i] = math.NaN(), math.NaN()

		if !step.Known {
			continue
		}

		bytesIn, bytesOut := step.Delta.BytesIn, step.Delta.BytesOut

		if previous := previousSample(read.items, baseline, i); previous != nil && counterStartedAgain(step, read.lowest, i, *previous) {
			total, ok, err := dayTotal(ctx, repo, request, bucket, read.plotTimes[i], *previous)

			if ctx.Err() != nil {
				return spi.DataResponse{}, ctx.Err()
			}

			// A day that could not be added up is not known, which is better than a number that is known to be low.
			if err != nil || !ok {
				continue
			}

			bytesIn, bytesOut = total.in, total.out
		}

		in[i], out[i] = float64(bytesIn), float64(bytesOut)
	}

	return spi.DataResponse{Times: times, Columns: []spi.DataColumn{
		{Name: "bytes_in", Unit: "B", Values: spi.Values(in)},
		{Name: "bytes_out", Unit: "B", Values: spi.Values(out)},
	}}, nil
}

// previousSample is the sample that the item at the index is compared with: the one before it, or the baseline for the first.
func previousSample(items []traffic.Item, baseline *traffic.Sample, index int) *traffic.Sample {
	before := index - 1

	for before >= 0 && items[before].Glitch {
		before--
	}

	if before < 0 {
		return baseline
	}

	if !items[before].Present {
		return nil
	}

	return &items[before].Sample
}

// counterStartedAgain is whether a counter began again from zero in the bucket: the delta says the host restarted, or a counter in the
// bucket was lower than the last one of the bucket before. A counter only goes up, so the second is true of a reset whether or not the
// host's uptime was stored, which it was not for most of the history.
func counterStartedAgain(step traffic.Step, lowest []lowestCounters, index int, previous traffic.Sample) bool {
	if step.Delta.Restarted {
		return true
	}

	if index >= len(lowest) || !lowest[index].known {
		return false
	}

	return lowest[index].in < previous.BytesIn || lowest[index].out < previous.BytesOut
}

// dayBytes are a number of bytes received and sent.
type dayBytes struct {
	in  uint64
	out uint64
}

// dayTotal is the traffic of a day from its rows, added up one pair at a time (see traffic.Total), from the sample before the day
// to the last row of the day. ok is false if the day has too many rows to read, or none that could be compared.
func dayTotal(
	ctx context.Context, repo tracking.TrackableHistoryRepo, request spi.DataRequest, bucket tracking.Bucket, dayStart time.Time,
	previous traffic.Sample) (total dayBytes, ok bool, err error) {
	rows := request
	rows.From = dayStart
	rows.To = minTime(nextDayStart(dayStart, bucket), request.To)
	rows.MaxPoints = timeline.DefaultMaxRows

	read, err := readItems(ctx, repo, rows, tracking.Bucket{}, false)

	if err != nil || read.truncated {
		return dayBytes{}, false, err
	}

	total.in, total.out, ok = traffic.Total(previous, read.items)

	return total, ok, nil
}

// nextDayStart is where the bucket that starts at the time ends: a day later by the calendar of its zone, or 24 hours.
func nextDayStart(start time.Time, bucket tracking.Bucket) time.Time {
	if bucket.CalendarDay {
		if zone, err := time.LoadLocation(bucket.TimeZone); err == nil {
			local := start.In(zone)

			return time.Date(local.Year(), local.Month(), local.Day()+1, 0, 0, 0, 0, zone).Add(-time.Nanosecond)
		}
	}

	return start.Add(bucket.Width - time.Nanosecond)
}

func minTime(a time.Time, b time.Time) time.Time {
	if b.IsZero() || a.Before(b) {
		return a
	}

	return b
}

// bucketWidth is how wide a bucket is, which for a calendar day is the longest a day can be, with a clock change.
func bucketWidth(bucket tracking.Bucket) time.Duration {
	if bucket.CalendarDay {
		return 25 * time.Hour
	}

	return bucket.Width
}
