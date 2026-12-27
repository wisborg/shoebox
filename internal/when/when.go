// Package when is a time a photo was made, as its metadata gives it: to a
// year, a month, a day, a minute or a second, and in a zone or not.
package when

import "time"

// Time is when a photo was made, to its Precision: what is finer than it
// is not known, and At has it at its least (the first of the month, the
// month's first day, midnight). Zoned: At is in its offset from UTC. If
// not, At is in UTC only as a carrier, of a clock in a zone not known.
type Time struct {
	At        time.Time
	Precision Precision
	Zoned     bool
}

// Precision is how much of a Time is known. Second has At's fraction of a
// second too, where one is given.
type Precision int

const (
	Year Precision = iota + 1
	Month
	Day
	Minute
	Second
)
