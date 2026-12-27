package traffic

import (
	"math"
	"testing"
	"time"
)

var start = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

func sample(offset time.Duration, in uint64, out uint64) Sample {
	return Sample{Time: start.Add(offset), BytesIn: in, BytesOut: out, HostUptimeSeconds: 1_000_000}
}

func TestBetween_SimpleIncrease(t *testing.T) {
	d := Between(sample(0, 1000, 500), sample(time.Minute, 4000, 900))

	if !d.Valid || d.BytesIn != 3000 || d.BytesOut != 400 || d.Restarted {
		t.Fatalf("unexpected %+v", d)
	}
}

func TestBetween_NoTimePassedIsNotComparable(t *testing.T) {
	if d := Between(sample(0, 1, 1), sample(0, 2, 2)); d.Valid {
		t.Fatalf("expected invalid, got %+v", d)
	}

	if d := Between(sample(0, 1, 1), sample(500*time.Millisecond, 2, 2)); d.Valid {
		t.Fatalf("a sub-second step must not be compared: %+v", d)
	}
}

func TestBetween_AHostRestartStartsTheCountersFromZero(t *testing.T) {
	current := sample(time.Minute, 700, 300)
	current.HostUptimeSeconds = 45 // up for less time than has passed since the previous sample

	d := Between(sample(0, 9_000_000, 9_000_000), current)

	if !d.Valid || !d.Restarted || d.BytesIn != 700 || d.BytesOut != 300 {
		t.Fatalf("unexpected %+v", d)
	}
}

func TestBetween_AnUnknownUptimeIsNotARestart(t *testing.T) {
	current := sample(time.Minute, 5000, 5000)
	current.HostUptimeSeconds = 0

	d := Between(sample(0, 1000, 1000), current)

	if !d.Valid || d.Restarted || d.BytesIn != 4000 {
		t.Fatalf("a zero uptime must not be read as a restart: %+v", d)
	}
}

func TestBetween_A32BitCounterThatWrapsIsCountedAcrossTheWrap(t *testing.T) {
	previous := sample(0, math.MaxUint32-99, 0)
	current := sample(time.Minute, 400, 0)
	current.MaxIn = math.MaxUint32

	d := Between(previous, current)

	// 100 bytes to the wrap, one more to reach zero, then 400.
	if !d.Valid || d.BytesIn != 500 || d.Restarted {
		t.Fatalf("unexpected %+v", d)
	}
}

func TestBetween_TheWidthIsInferredWhenNotKnown(t *testing.T) {
	d := Between(sample(0, math.MaxUint32-9, 0), sample(time.Minute, 10, 0))

	if !d.Valid || d.BytesIn != 20 {
		t.Fatalf("a small backwards step on a counter that was near the 32-bit limit is a wrap: %+v", d)
	}
}

func TestBetween_A64BitCounterGoingBackwardsIsAResetNotAWrap(t *testing.T) {
	previous := sample(0, 5_000_000_000, 0) // above the 32-bit limit, so a 64-bit counter
	current := sample(time.Minute, 1000, 0)
	current.MaxIn = math.MaxUint64

	d := Between(previous, current)

	if !d.Valid || !d.Restarted || d.BytesIn != 1000 {
		t.Fatalf("unexpected %+v", d)
	}
}

func TestBetween_AnIncreaseFasterThanTheLinkIsRejected(t *testing.T) {
	previous := sample(0, 0, 0)
	current := sample(time.Minute, 100_000_000_000, 0) // 13 Gbps over a minute
	current.SpeedBps = 1_000_000_000

	if d := Between(previous, current); d.Valid || d.BytesIn != 0 {
		t.Fatalf("expected the spike to be rejected, got %+v", d)
	}

	current.BytesIn = 7_000_000_000 // just under a gigabit for a minute
	if d := Between(previous, current); !d.Valid {
		t.Fatalf("a rate the link can carry must be accepted: %+v", d)
	}
}

func TestBetween_TheSaturatedSpeedValueIsNotUsedToJudgeADelta(t *testing.T) {
	current := sample(time.Minute, 100_000_000_000, 0)
	current.SpeedBps = math.MaxUint32

	if d := Between(sample(0, 0, 0), current); !d.Valid {
		t.Fatalf("an ifSpeed of 4294967295 only means at least that fast: %+v", d)
	}
}

func TestBetween_AWrapAfterASpuriousUptimeOfZeroIsStillCheckedAgainstTheLinkSpeed(t *testing.T) {
	// A device restart with unknown uptime looks like a wrap of a 32-bit counter, which is nearly a full counter of
	// traffic. The link speed catches it.
	previous := sample(0, 3_000_000_000, 0)
	current := sample(time.Minute, 5000, 0)
	current.HostUptimeSeconds = 0
	current.MaxIn = math.MaxUint32
	current.SpeedBps = 100_000_000

	if d := Between(previous, current); d.Valid {
		t.Fatalf("expected the apparent wrap to be rejected as faster than the link, got %+v", d)
	}
}
