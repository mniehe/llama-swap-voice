// Package recordingid holds the format of a recording's id, which names the
// recording's files. It stands alone so that the store and the archive can
// share it.
package recordingid

import (
	"regexp"
	"time"
)

// TimeLayout is the UTC time an id starts with.
const TimeLayout = "20060102T150405Z"

var pattern = regexp.MustCompile(`^\d{8}T\d{6}Z-[0-9a-f]{8}$`)

// Valid reports whether id has the format, a real time included. A valid id
// holds no separator and no dot, so it cannot lead a path elsewhere.
func Valid(id string) bool {
	if !pattern.MatchString(id) {
		return false
	}

	_, err := time.Parse(TimeLayout, id[:len(TimeLayout)])
	return err == nil
}
