package common

import "time"

// RestoreTimeout bounds the history queries of a restore of an entity's state. It is shorter than LoadWaitTimeout, so
// that a restore that is going to fail does so before live tracking gives up waiting for it.
const RestoreTimeout = 8 * time.Second

// LoadWaitTimeout is how long live tracking of a host and its interfaces is held back, in all, for their restores.
const LoadWaitTimeout = 10 * time.Second

// MonthRestoreTimeout bounds the background restore of an interface's daily totals for the month.
const MonthRestoreTimeout = 2 * time.Minute

// MarkerLookback is how far back a restore searches the history of a field for the last time it changed, when the stored
// rows do not carry the time of the change (rows written before it was stored). A change older than this is not found,
// and its time is left unknown.
const MarkerLookback = 30 * 24 * time.Hour
