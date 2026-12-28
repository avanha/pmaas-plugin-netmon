package traffic

import (
	"testing"
	"time"
)

const big = 140_000_000_000

func TestIsGlitch_ALowReadingBetweenTwoGoodOnesIsABadReadingAndAResetIsNot(t *testing.T) {
	before := sample(0, big, big)
	low := sample(time.Minute, 2_800_000_000, 2_700_000_000)
	after := sample(2*time.Minute, big+1000, big+1000)

	if !IsGlitch(before, low, after) {
		t.Error("the counters went back and then came back to where they were")
	}

	// A counter that started again does not come back to where it was.
	if IsGlitch(before, low, sample(2*time.Minute, 2_800_005_000, 2_700_005_000)) {
		t.Error("a reset goes on from where it started")
	}

	if IsGlitch(before, sample(time.Minute, big+10, big+10), after) {
		t.Error("a counter that went up is traffic")
	}

	// One of the two counters is enough to dip, but both have to be back.
	if !IsGlitch(before, sample(time.Minute, big+5, 100), after) {
		t.Error("one counter dipped")
	}

	if IsGlitch(before, low, sample(2*time.Minute, big+1000, big-1)) {
		t.Error("one counter has not come back")
	}
}

func TestFilter_DropsABadReadingEvenWhenTheNextOneIsInAnotherBatch(t *testing.T) {
	samples := []Sample{
		sample(0, big, big), sample(time.Minute, 2_800_000_000, 2_700_000_000), sample(2*time.Minute, big+1000, big+1000), sample(3*time.Minute, big+2000, big+2000),
	}

	kept := DropGlitches(samples)

	if len(kept) != 3 || kept[1].BytesIn != big+1000 {
		t.Errorf("kept %+v", kept)
	}

	var f Filter

	var released []Sample

	for _, s := range samples {
		if good, ok := f.Push(s); ok {
			released = append(released, good)
		}
	}

	if good, ok := f.Flush(); ok {
		released = append(released, good)
	}

	if len(released) != 3 {
		t.Errorf("streamed: %+v", released)
	}

	// With the last sample low there is nothing to say it came back, so it is taken as it is: it may be a reset.
	if last := DropGlitches(samples[:2]); len(last) != 2 {
		t.Errorf("a last sample has no next to judge it: %+v", last)
	}
}

func TestStepsAndTotal_ABadReadingHasNoStepAndTheNextIsComparedWithTheOneBefore(t *testing.T) {
	items := []Item{
		{Present: true, Sample: sample(0, big, big)},
		{Present: true, Sample: sample(time.Minute, 2_800_000_000, 2_700_000_000)},
		{Present: true, Sample: sample(2*time.Minute, big+6000, big+3000)},
	}

	marked := MarkGlitches(items)

	if marked[0].Glitch || !marked[1].Glitch || marked[2].Glitch {
		t.Fatalf("marked %+v", marked)
	}

	if items[1].Glitch {
		t.Error("the items it was given are not changed")
	}

	steps := Steps(marked, nil, 10*time.Minute)

	if steps[1].Known || !steps[2].Known || steps[2].Delta.BytesIn != 6000 || steps[2].Elapsed != 2*time.Minute {
		t.Errorf("steps %+v", steps)
	}

	if in, out, ok := Total(sample(-time.Minute, big-1000, big-1000), marked); !ok || in != 7000 || out != 4000 {
		t.Errorf("total %d %d %v", in, out, ok)
	}
}
