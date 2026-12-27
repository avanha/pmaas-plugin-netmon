// Package traffic turns the cumulative octet counters an SNMP agent reports into the number of bytes moved between two
// samples. The same rule is used when a sample arrives live and when stored samples are replayed to restore state, so
// both give the same answer.
package traffic

import (
	"math"
	"time"
)

// Sample is what one poll of an interface saw.
type Sample struct {
	Time time.Time
	// HostUptimeSeconds is how long the host had been up; zero means it is not known.
	HostUptimeSeconds uint64
	BytesIn           uint64
	BytesOut          uint64
	// MaxIn and MaxOut are the largest values the counters can hold before they wrap. Zero means not known, and the width
	// is inferred from the values: a counter that has been above the 32-bit limit is a 64-bit counter.
	MaxIn  uint64
	MaxOut uint64
	// SpeedBps is the link speed in bits per second; zero means it is not known. The most an SNMP ifSpeed can say is
	// about 4.29 Gbps, and that value means "at least this fast", so it is not used to judge a delta.
	SpeedBps uint64
}

// Delta is the traffic between two samples.
type Delta struct {
	BytesIn  uint64
	BytesOut uint64
	// Restarted is true when the host restarted between the samples, so the counters began again from zero.
	Restarted bool
	// Valid is false when the samples cannot be compared: no time passed, or the result is faster than the link can go.
	// The byte counts are zero then.
	Valid bool
}

// slack allows for the two polls of a pair not being exactly the time apart that their timestamps say.
const slack = 1.1

// Between returns the traffic between a previous sample and a later one.
func Between(previous Sample, current Sample) Delta {
	elapsed := current.Time.Sub(previous.Time)
	elapsedSeconds := uint64(elapsed / time.Second)

	if elapsed <= 0 || elapsedSeconds == 0 {
		return Delta{}
	}

	// An unknown uptime is not a restart. Only a host that says it has been up for less time than has passed since the
	// previous sample has restarted.
	restarted := current.HostUptimeSeconds != 0 && current.HostUptimeSeconds <= elapsedSeconds

	in, inRestarted := counterDelta(previous.BytesIn, current.BytesIn, current.MaxIn, restarted)
	out, outRestarted := counterDelta(previous.BytesOut, current.BytesOut, current.MaxOut, restarted)

	if !plausible(in, elapsed, current.SpeedBps) || !plausible(out, elapsed, current.SpeedBps) {
		return Delta{}
	}

	return Delta{BytesIn: in, BytesOut: out, Restarted: restarted || inRestarted || outRestarted, Valid: true}
}

// counterDelta is the increase of one counter. It reports whether the counter was found to have started again from zero.
func counterDelta(previous uint64, current uint64, max uint64, hostRestarted bool) (uint64, bool) {
	if hostRestarted {
		return current, true
	}

	if current >= previous {
		return current - previous, false
	}

	// The counter went backwards without the host restarting, so it either wrapped or was reset.
	if max == 0 {
		max = inferMax(previous, current)
	}

	if max == math.MaxUint64 {
		// A 64-bit counter would take centuries to wrap, so this was a reset.
		return current, true
	}

	return max - previous + current + 1, false
}

func inferMax(previous uint64, current uint64) uint64 {
	if previous > math.MaxUint32 || current > math.MaxUint32 {
		return math.MaxUint64
	}

	return math.MaxUint32
}

// plausible reports whether a number of bytes could have moved in the time over a link of the given speed.
func plausible(bytes uint64, elapsed time.Duration, speedBps uint64) bool {
	if speedBps == 0 || speedBps >= math.MaxUint32 {
		return true
	}

	limit := float64(speedBps) / 8 * elapsed.Seconds() * slack

	return float64(bytes) <= limit
}
