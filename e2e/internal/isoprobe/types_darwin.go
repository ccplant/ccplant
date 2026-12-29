// Package isoprobe defines the Darwin isolation probe wire format.
package isoprobe

type Probe struct {
	Marker, Root         string
	UID, GID, PID, Child int
}

type Result struct {
	Probe            Probe
	Challenge, Error string
}
