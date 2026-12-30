package recordings

import (
	"fmt"
	"math"
)

// recordingSize is what one recording counts toward the dataset quota. Its
// fields are those of a row of the database's ListRecordingSizes query.
type recordingSize struct {
	ID            string
	Keep          bool
	AudioBytes    int64
	MetadataBytes int64
}

// dataset is what counts toward maxStoreBytes. One transaction reads all its
// sizes and makes the change they decide on.
type dataset struct {
	// recordings are oldest first.
	recordings   []recordingSize
	profileBytes int64
	// unreclaimedBytes is the size of the managed files that no recording
	// refers to and that are not deleted yet.
	unreclaimedBytes int64
}

// total adds every size up. It fails on a negative size or an overflow, which
// would otherwise hide data from the quota.
func (d *dataset) total() (int64, error) {
	total, err := addSizes(0, d.profileBytes, d.unreclaimedBytes)
	for i := 0; i < len(d.recordings) && err == nil; i++ {
		total, err = addSizes(total, d.recordings[i].AudioBytes, d.recordings[i].MetadataBytes)
	}
	return total, err
}

func addSizes(total int64, sizes ...int64) (int64, error) {
	for _, size := range sizes {
		if size < 0 {
			return 0, fmt.Errorf("measure the dataset: a size is negative: %d", size)
		}
		if size > math.MaxInt64-total {
			return 0, fmt.Errorf("measure the dataset: %d and %d bytes overflow", total, size)
		}
		total += size
	}
	return total, nil
}

// planAdmission returns the ids of the recordings to delete so that the
// recording incoming, which d already holds, fits under the quota: the
// fewest, oldest first, and neither incoming nor a kept one. It returns
// ErrFull and no ids when those cannot make enough room. It deletes nothing.
// On an error the caller rolls back the transaction that inserted incoming.
func (d *dataset) planAdmission(incoming string) ([]string, error) {
	total, err := d.total()
	if err != nil {
		return nil, err
	}

	var victims []string
	found := false
	for i := range d.recordings {
		rec := &d.recordings[i]
		if rec.ID == incoming {
			found = true
			continue
		}
		if rec.Keep || total <= maxStoreBytes {
			continue
		}
		victims = append(victims, rec.ID)
		total -= rec.AudioBytes + rec.MetadataBytes
	}

	if !found {
		return nil, fmt.Errorf("plan admission: the dataset does not hold recording %q", incoming)
	}
	if total > maxStoreBytes {
		return nil, fmt.Errorf("%w: %d bytes would remain without every temporary recording, over the %d-byte cap", ErrFull, total, maxStoreBytes)
	}
	return victims, nil
}

// checkEdit returns ErrFull when an edit grew the dataset from before to
// after and past the quota. An edit never deletes a recording to make room.
// On an error the caller rolls back the transaction that made the edit.
func checkEdit(before, after *dataset) error {
	oldTotal, err := before.total()
	if err != nil {
		return err
	}
	newTotal, err := after.total()
	if err != nil {
		return err
	}

	if newTotal > oldTotal && newTotal > maxStoreBytes {
		return fmt.Errorf("%w: the edit would take the dataset to %d bytes, over the %d-byte cap", ErrFull, newTotal, maxStoreBytes)
	}
	return nil
}
