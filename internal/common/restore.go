package common

import "time"

// RestoreTimeout bounds the history queries of a restore of an entity's state. It is shorter than LoadWaitTimeout, so
// that a restore that is going to fail does so before live tracking gives up waiting for it.
const RestoreTimeout = 8 * time.Second

// LoadWaitTimeout is how long live tracking of a host and its interfaces is held back, in all, for their restores.
const LoadWaitTimeout = 10 * time.Second

// MonthRestoreTimeout bounds the background restore of an interface's daily totals for the month.
const MonthRestoreTimeout = 2 * time.Minute
