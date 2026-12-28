package traffic

import (
	"math"
	"testing"
	"time"
)

var stepStart = time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)

func sampleAt(minutes int, in uint64, out uint64) Item {
	return Item{Present: true, Sample: Sample{Time: stepStart.Add(time.Duration(minutes) * time.Minute), BytesIn: in, BytesOut: out}}
}

func TestSteps_AreTheTrafficBetweenEachItemAndTheOneBeforeIt(t *testing.T) {
	items := []Item{sampleAt(0, 1000, 100), sampleAt(1, 7000, 400), sampleAt(2, 7000, 400)}

	steps := Steps(items, nil, 3*time.Minute)

	if steps[0].Known {
		t.Error("the first has nothing before it")
	}

	if !steps[1].Known || steps[1].Delta.BytesIn != 6000 || steps[1].Delta.BytesOut != 300 || steps[1].Elapsed != time.Minute {
		t.Errorf("second: %+v", steps[1])
	}

	if !steps[2].Known || steps[2].Delta.BytesIn != 0 {
		t.Errorf("no traffic is traffic of zero: %+v", steps[2])
	}
}

func TestSteps_TheFirstItemIsComparedWithTheBaselineIfThereIsOne(t *testing.T) {
	baseline := sampleAt(-1, 500, 50).Sample

	steps := Steps([]Item{sampleAt(0, 1500, 150)}, &baseline, 3*time.Minute)

	if !steps[0].Known || steps[0].Delta.BytesIn != 1000 {
		t.Errorf("%+v", steps[0])
	}

	// A baseline too long before is not compared.
	old := sampleAt(-60, 500, 50).Sample

	if Steps([]Item{sampleAt(0, 1500, 150)}, &old, 3*time.Minute)[0].Known {
		t.Error("an hour before is a gap")
	}
}

func TestSteps_AMissingItemAndTheOneAfterItAreNotKnownAndSamplesFarApartAreNotCompared(t *testing.T) {
	items := []Item{sampleAt(0, 0, 0), {}, sampleAt(2, 1000, 0), sampleAt(3, 2000, 0), sampleAt(20, 3000, 0)}

	steps := Steps(items, nil, 3*time.Minute)

	for i, want := range []bool{false, false, false, true, false} {
		if steps[i].Known != want {
			t.Errorf("item %d known %v, want %v", i, steps[i].Known, want)
		}
	}
}

func TestSteps_ASampleThatCannotBeComparedIsNotKnown(t *testing.T) {
	// Faster than the link: 10 MB in a minute over 1 Mbps.
	fast := sampleAt(1, 10_000_000, 0)
	fast.Sample.SpeedBps = 1_000_000

	// The host restarted between the samples: the counters began again.
	restarted := sampleAt(3, 500, 0)
	restarted.Sample.HostUptimeSeconds = 30

	steps := Steps([]Item{sampleAt(0, 0, 0), fast, sampleAt(2, 10_000_000, 0), restarted}, nil, 3*time.Minute)

	if steps[1].Known {
		t.Error("faster than the link can go")
	}

	if !steps[3].Known || !steps[3].Delta.Restarted || steps[3].Delta.BytesIn != 500 {
		t.Errorf("a restart gives what the counter has counted since: %+v", steps[3])
	}

	// A time that did not advance is not a step.
	same := []Item{sampleAt(0, 0, 0), sampleAt(0, 5, 0)}

	if Steps(same, nil, time.Minute)[1].Known {
		t.Error("no time passed")
	}
}

func TestBitsPerSecond_IsEightBitsABytePerSecond(t *testing.T) {
	if got := BitsPerSecond(7500, time.Minute); math.Abs(got-1000) > 1e-9 {
		t.Errorf("%v", got)
	}
}

func TestTotal_AddsWhatEachPairMovedSoACounterThatStartedAgainDoesNotLoseWhatCameBefore(t *testing.T) {
	// A 64-bit counter, which is how a drop is told from a wrap: it was at 10 billion, moved 800 bytes, started again from zero, and
	// counted 50, then 300 more. The difference of the ends would say 300 - 200 and lose the rest; the pairs say 800 + 50 + 300.
	const base = 10_000_000_000

	items := []Item{sampleAt(1, base+800, base+80), sampleAt(2, 50, 10), sampleAt(3, 350, 70)}

	in, out, ok := Total(sampleAt(0, base, base).Sample, items)

	if !ok || in != 800+50+300 || out != 80+10+60 {
		t.Errorf("got %d %d %v", in, out, ok)
	}

	// A host that says it restarted is told by its uptime, whatever the size of the counters.
	restarted := sampleAt(2, 50, 0)
	restarted.Sample.HostUptimeSeconds = 30

	if in, _, ok := Total(sampleAt(0, 1000, 0).Sample, []Item{sampleAt(1, 1800, 0), restarted, sampleAt(3, 350, 0)}); !ok || in != 800+50+300 {
		t.Errorf("by uptime: got %d %v", in, ok)
	}
}

func TestTotal_SkipsAMissingItemAndAPairThatCannotBeComparedAndSaysWhenNoneCould(t *testing.T) {
	baseline := sampleAt(0, 0, 0).Sample

	// 100 for the first pair. The missing item is skipped. The next is at the same time as the first, so that pair adds nothing, but
	// the sample is the one the last is compared with: 1299 - 999 = 300.
	items := []Item{sampleAt(1, 100, 0), {}, sampleAt(1, 999, 0), sampleAt(3, 1299, 0)}

	if in, _, ok := Total(baseline, items); !ok || in != 100+300 {
		t.Errorf("got %d %v", in, ok)
	}

	if _, _, ok := Total(baseline, []Item{{}, {}}); ok {
		t.Error("nothing to compare")
	}

	if _, _, ok := Total(baseline, nil); ok {
		t.Error("no items")
	}
}

func TestTotal_AGapWithNoRowsIsWhatMovedInIt(t *testing.T) {
	// Counters keep counting while nothing is stored: a day with a quiet hour is still the whole day's traffic.
	items := []Item{sampleAt(10, 1000, 0), sampleAt(300, 5000, 0)}

	in, _, ok := Total(sampleAt(0, 0, 0).Sample, items)

	if !ok || in != 5000 {
		t.Errorf("got %d %v", in, ok)
	}
}
