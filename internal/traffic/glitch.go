package traffic

// IsGlitch is whether the current sample is a lone bad reading between two good ones: a counter of it is lower than the one before,
// and the next sample is back at or above the one before, in both counters. A counter that was reset or wrapped does not come back to
// where it was by the next sample, so this is a reading that was wrong, as when a 64-bit counter was read as its lowest 32 bits, and
// not traffic. Counting it would count the dip as traffic, and then the whole of the climb back up.
func IsGlitch(previous Sample, current Sample, next Sample) bool {
	dipped := current.BytesIn < previous.BytesIn || current.BytesOut < previous.BytesOut

	return dipped && next.BytesIn >= previous.BytesIn && next.BytesOut >= previous.BytesOut
}

// Filter drops the glitches (see IsGlitch) from a stream of samples, which it must see one ahead of the one it is judging.
type Filter struct {
	last *Sample
	held *Sample
}

// Push gives the filter the next sample, and returns the one that is now known to be good, if there is one: the sample it held, which
// was judged by this one.
func (f *Filter) Push(sample Sample) (Sample, bool) {
	incoming := sample

	if f.held == nil {
		f.held = &incoming

		return Sample{}, false
	}

	if f.last != nil && IsGlitch(*f.last, *f.held, incoming) {
		f.held = &incoming

		return Sample{}, false
	}

	released := *f.held
	f.last = &released
	f.held = &incoming

	return released, true
}

// Flush returns the sample that is still held, which has no next one to be judged by and is taken as good, at the end of the stream.
func (f *Filter) Flush() (Sample, bool) {
	if f.held == nil {
		return Sample{}, false
	}

	released := *f.held
	f.last, f.held = &released, nil

	return released, true
}

// DropGlitches is the samples without the glitches among them.
func DropGlitches(samples []Sample) []Sample {
	var filter Filter

	kept := make([]Sample, 0, len(samples))

	for _, sample := range samples {
		if good, ok := filter.Push(sample); ok {
			kept = append(kept, good)
		}
	}

	if good, ok := filter.Flush(); ok {
		kept = append(kept, good)
	}

	return kept
}

// MarkGlitches marks the items that are glitches (see IsGlitch), judged against the nearest items on each side that are present and
// are not glitches themselves. A first or last item is not judged, since it has no neighbor on one side.
func MarkGlitches(items []Item) []Item {
	marked := make([]Item, len(items))
	copy(marked, items)

	var previous *Sample

	for i := range marked {
		if !marked[i].Present {
			previous = nil

			continue
		}

		if previous != nil && i+1 < len(marked) && marked[i+1].Present && IsGlitch(*previous, marked[i].Sample, marked[i+1].Sample) {
			marked[i].Glitch = true

			continue
		}

		sample := marked[i].Sample
		previous = &sample
	}

	return marked
}
