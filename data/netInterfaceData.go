package data

import (
	"net"
	"reflect"
	"strings"
	"time"

	commonslices "github.com/avanha/pmaas-common/slices"
)

const NetInterfaceDataHistorySize = 64
const NetInterfaceDailyHistorySize = 64

type NetInterfaceData struct {
	// PmaasEntityId is the id of the interface as an entity, which a page asks for the interface's data by. It is not stored.
	PmaasEntityId             string
	Index                     uint32    `track:"onchange"`
	Name                      string    `track:"onchange,maxLength=255"`
	Status                    string    `track:"onchange,maxLength=30"`
	PhysAddress               string    `track:"onchange,name=PhysicalAddress,maxLength=100"`
	IpV4Addresses             []string  `track:"onchange,dataType=varchar,maxLength=150"`
	LastIpV4AddressChangeTime time.Time `track:"onchange"`
	IpAddresses               []net.IP  `track:"onchange,dataType=varchar,maxLength=255"`
	LastIpAddressesChangeTime time.Time `track:"onchange"`
	BytesIn                   uint64    `track:"always"`
	BytesOut                  uint64    `track:"always"`
	PacketsIn                 uint64    `track:"always"`
	PacketsOut                uint64    `track:"always"`
	ErrorsIn                  uint64    `track:"always"`
	ErrorsOut                 uint64    `track:"always"`
	DiscardsIn                uint64    `track:"always"`
	DiscardsOut               uint64    `track:"always"`
	LastUpdateTime            time.Time `track:"always"`
	// HostUptimeSeconds is the uptime of the host when this was sampled, which tells a counter that wrapped from one
	// that started again. Zero means it was not known, and is stored as NULL.
	HostUptimeSeconds uint64 `track:"always,nullable"`
	// Speed is the link speed in bits per second, as the host reports it (ifSpeed, which stops at 4294967295).
	Speed               uint64 `track:"onchange,dataType=bigint"`
	CurrentHistoryIndex uint
	BytesInRateHistory  [NetInterfaceDataHistorySize]uint64
	BytesOutRateHistory [NetInterfaceDataHistorySize]uint64
	// RateKnown has a bit set for each slot of the rate histories that holds a rate. A slot that was never filled, or
	// that spans a gap in the data, is not zero traffic, it is no data.
	RateKnown       uint64
	CurrentDayIndex uint
	DailyBytesIn    [NetInterfaceDailyHistorySize]uint64
	DailyBytesOut   [NetInterfaceDailyHistorySize]uint64
}

func (d *NetInterfaceData) GetBytesInRateHistory(limit int) []uint64 {
	return GetHistory(&d.BytesInRateHistory, d.CurrentHistoryIndex, limit)
}

func (d *NetInterfaceData) GetBytesOutRateHistory(limit int) []uint64 {
	return GetHistory(&d.BytesOutRateHistory, d.CurrentHistoryIndex, limit)
}

// RateKnownAt reports whether a slot of the rate histories holds a rate.
func (d *NetInterfaceData) RateKnownAt(slot uint) bool {
	return d.RateKnown&(1<<(slot%NetInterfaceDataHistorySize)) != 0
}

// SetRateKnown marks a slot of the rate histories as holding a rate, or as having none.
func (d *NetInterfaceData) SetRateKnown(slot uint, known bool) {
	bit := uint64(1) << (slot % NetInterfaceDataHistorySize)

	if known {
		d.RateKnown |= bit
	} else {
		d.RateKnown &^= bit
	}
}

// CurrentRateKnown reports whether the current slot of the rate histories holds a rate.
func (d *NetInterfaceData) CurrentRateKnown() bool {
	return d.RateKnownAt(d.CurrentHistoryIndex)
}

// GetRateKnownHistory returns, in the same order as GetBytesInRateHistory, whether each entry holds a rate.
func (d *NetInterfaceData) GetRateKnownHistory(limit int) []bool {
	if limit > NetInterfaceDataHistorySize {
		limit = NetInterfaceDataHistorySize
	}

	result := make([]bool, limit)
	startIdx := (int(d.CurrentHistoryIndex) + NetInterfaceDataHistorySize + 1 - limit) & (NetInterfaceDataHistorySize - 1)

	for i := range result {
		result[i] = d.RateKnownAt(uint((startIdx + i) % NetInterfaceDataHistorySize))
	}

	return result
}

// GetHistory retrieves a slice of the recent history data up to the specified limit.  The history is returned
// in chronological order, with the oldest entry in position zero of the result slice.
func GetHistory(src *[NetInterfaceDataHistorySize]uint64, currentIndex uint, limit int) []uint64 {
	// Clamp limit to buffer size
	if limit > NetInterfaceDataHistorySize {
		limit = NetInterfaceDataHistorySize
	}

	// Use int for slice indexing and calculations
	curr := int(currentIndex)

	result := make([]uint64, limit)

	// Calculate start index (chronological start)
	// Logic: End is at currentIndex. Start is 'limit - 1' steps back.
	// We add 'size' before subtracting to handle the wrap-around case cleanly.
	startIdx := (curr + NetInterfaceDataHistorySize + 1 - limit) & (NetInterfaceDataHistorySize - 1)

	// Determine if the range wraps around the end of the buffer
	firstChunkLen := NetInterfaceDataHistorySize - startIdx

	if limit <= firstChunkLen {
		// Contiguous read (no wrap-around)
		copy(result, src[startIdx:startIdx+limit])
	} else {
		// Wrap-around read
		// 1. Copy from startIdx to the end of the buffer
		copy(result, src[startIdx:])
		// 2. Copy the remaining items from the beginning of the buffer
		copy(result[firstChunkLen:], src[:limit-firstChunkLen])
	}

	return result
}

func GetDailyHistory(src *[NetInterfaceDailyHistorySize]uint64, currentIndex int, limit int) []uint64 {
	// Clamp limit to buffer size
	if limit > NetInterfaceDailyHistorySize {
		panic("limit exceeds buffer size")
	}

	result := make([]uint64, limit)

	// Calculate start index (chronological start)
	// Logic: End is at currentIndex. Start is 'limit - 1' steps back.
	// We add 'size' before subtracting to handle the wrap-around case cleanly.
	startIdx := (currentIndex + NetInterfaceDailyHistorySize + 1 - limit) & (NetInterfaceDailyHistorySize - 1)

	// Determine if the range wraps around the end of the buffer
	firstChunkLen := NetInterfaceDailyHistorySize - startIdx

	if limit <= firstChunkLen {
		// Contiguous read (no wrap-around)
		copy(result, src[startIdx:startIdx+limit])
	} else {
		// Wrap-around read
		// 1. Copy from startIdx to the end of the buffer
		copy(result, src[startIdx:])
		// 2. Copy the remaining items from the beginning of the buffer
		copy(result[firstChunkLen:], src[:limit-firstChunkLen])
	}

	return result
}

func (d *NetInterfaceData) GetCurrentMonthTotalBytesIn() uint64 {
	in, _ := d.GetCurrentMonthTotalBytes()
	return in
}

func (d *NetInterfaceData) GetCurrentMonthTotalBytesOut() uint64 {
	_, out := d.GetCurrentMonthTotalBytes()
	return out
}

// GetCurrentMonthTotalBytes calculates the total bytes in and out for the current month
// based on the last update time.
func (d *NetInterfaceData) GetCurrentMonthTotalBytes() (uint64, uint64) {
	if d.LastUpdateTime.IsZero() {
		return 0, 0
	}

	daysInMonth := d.LastUpdateTime.Day()

	bytesIn := GetDailyHistory(&d.DailyBytesIn, int(d.CurrentDayIndex), daysInMonth)
	bytesOut := GetDailyHistory(&d.DailyBytesOut, int(d.CurrentDayIndex), daysInMonth)

	var totalIn, totalOut uint64
	for _, val := range bytesIn {
		totalIn += val
	}
	for _, val := range bytesOut {
		totalOut += val
	}

	return totalIn, totalOut
}

var NetInterfaceDataType = reflect.TypeOf((*NetInterfaceData)(nil)).Elem()

// NetInterfaceDataToInsertArgs returns the values of the tracked fields, in the order the fields are declared in
// NetInterfaceData.
func NetInterfaceDataToInsertArgs(genericDataPointer *any) ([]any, error) {
	data := (*genericDataPointer).(NetInterfaceData)
	args := []any{
		data.Index,
		data.Name,
		data.Status,
		stringEmptyToNil(data.PhysAddress),
		stringEmptyToNil(strings.Join(data.IpV4Addresses, ",")),
		timeEmptyToNil(data.LastIpV4AddressChangeTime),
		stringEmptyToNil(
			strings.Join(
				commonslices.Apply(
					data.IpAddresses,
					func(ip *net.IP) string { return ip.String() }),
				","),
		),
		timeEmptyToNil(data.LastIpAddressesChangeTime),
		data.BytesIn,
		data.BytesOut,
		data.PacketsIn,
		data.PacketsOut,
		data.ErrorsIn,
		data.ErrorsOut,
		data.DiscardsIn,
		data.DiscardsOut,
		timeEmptyToNil(data.LastUpdateTime),
		zeroToNil(data.HostUptimeSeconds),
		zeroToNil(data.Speed),
	}
	return args, nil
}

// NetInterfaceDataRestore completes a sample read back from history: the address lists are stored as comma-separated
// text, which cannot be filled in by field type alone.
func NetInterfaceDataRestore(genericDataPointer *any, row map[string]any) error {
	restored := (*genericDataPointer).(NetInterfaceData)
	restored.IpV4Addresses = splitList(row["IpV4Addresses"])
	restored.IpAddresses = nil

	for _, text := range splitList(row["IpAddresses"]) {
		if ip := net.ParseIP(text); ip != nil {
			restored.IpAddresses = append(restored.IpAddresses, ip)
		}
	}

	*genericDataPointer = restored

	return nil
}

func splitList(value any) []string {
	text, ok := value.(string)

	if !ok || text == "" {
		return nil
	}

	return strings.Split(text, ",")
}

func zeroToNil(value uint64) any {
	if value == 0 {
		return nil
	}

	return value
}

func stringEmptyToNil(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func timeEmptyToNil(time time.Time) any {
	if time.IsZero() {
		return nil
	}
	return time
}
