package traffic

import "time"

// Item is a point of a series of samples: a sample, or none for a stretch in which no row was stored.
type Item struct {
	Sample  Sample
	Present bool
	// Glitch is true for a sample that is a bad reading (see MarkGlitches). It has no step, and the one after it is compared with the
	// one before it.
	Glitch bool
}

// Step is the traffic since the item before.
type Step struct {
	Delta Delta
	// Elapsed is the time between the two samples, which is what a rate is of.
	Elapsed time.Duration
	// Known is false when it cannot be said what the traffic was: there is no sample, or none before it, or the samples are so far
	// apart that what is between them is a time nothing was heard (the server was not running), or the delta is not valid.
	Known bool
}

// Steps is the traffic between each item of a series and the one before it. The first item is compared with the baseline, a sample
// from before the series, if there is one. Samples more than maxGap apart are not compared, since the traffic between them is spread
// over a time in which there may have been none of it: a rate over it would be a guess that looks like a measurement.
func Steps(items []Item, baseline *Sample, maxGap time.Duration) []Step {
	steps := make([]Step, len(items))

	for i, item := range items {
		if !item.Present {
			continue
		}

		if item.Glitch {
			continue
		}

		var previous *Sample

		before := i - 1

		for before >= 0 && items[before].Glitch {
			before--
		}

		if before < 0 {
			previous = baseline
		} else if items[before].Present {
			previous = &items[before].Sample
		}

		if previous == nil {
			continue
		}

		elapsed := item.Sample.Time.Sub(previous.Time)

		if elapsed <= 0 || elapsed > maxGap {
			continue
		}

		delta := Between(*previous, item.Sample)

		if !delta.Valid {
			continue
		}

		steps[i] = Step{Delta: delta, Elapsed: elapsed, Known: true}
	}

	return steps
}

// BitsPerSecond is the rate of a number of bytes moved in a time.
func BitsPerSecond(bytes uint64, elapsed time.Duration) float64 {
	return float64(bytes) * 8 / elapsed.Seconds()
}

// Total is the traffic from the baseline through each of the items, in order, found one pair of neighbors at a time by the delta rule.
// It is for a stretch in which a counter started again: the difference between the last counter and the baseline would count only
// what was counted since, where this counts what each pair did. An item that is not present is skipped, and a pair that cannot be
// compared (no time passed, or faster than the link can go) adds nothing. Time with no rows between two samples is not a gap here,
// since the counters kept counting through it and the pair has what moved in it. ok is false if no pair could be compared.
func Total(baseline Sample, items []Item) (in uint64, out uint64, ok bool) {
	previous := baseline

	for _, item := range items {
		if !item.Present || item.Glitch {
			continue
		}

		if delta := Between(previous, item.Sample); delta.Valid {
			in += delta.BytesIn
			out += delta.BytesOut
			ok = true
		}

		previous = item.Sample
	}

	return in, out, ok
}
