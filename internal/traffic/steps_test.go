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
