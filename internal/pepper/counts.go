package pepper

// Counts counts stored values by the fingerprint of the pepper that keyed them (the pepper_id
// columns), for `paymesh keys pepper-status`.
type Counts struct {
	// ByID maps a pepper fingerprint to the number of values it keyed.
	ByID map[string]int64
	// Unknown counts values without a fingerprint: stored before fingerprints were kept and not
	// backfilled yet (the backfill runs at startup outside a rotation).
	Unknown int64
	// Unpeppered counts values no pepper keys (legacy password hashes, converted at the user's
	// next sign-in).
	Unpeppered int64
}

// Add records n values keyed by the pepper with fingerprint id (nil: not recorded).
func (c *Counts) Add(id *string, n int64) {
	if id == nil || *id == "" {
		c.Unknown += n
		return
	}
	if c.ByID == nil {
		c.ByID = map[string]int64{}
	}
	c.ByID[*id] += n
}

// Split classifies the counts by s: keyed by the current pepper, by the previous one, and by
// any other pepper (one no longer configured: those values cannot be verified any more).
func (c Counts) Split(s Set) (current, previous, other int64) {
	for id, n := range c.ByID {
		switch {
		case id == s.ID():
			current += n
		case s.Rotating() && id == s.PreviousID():
			previous += n
		default:
			other += n
		}
	}
	return current, previous, other
}
