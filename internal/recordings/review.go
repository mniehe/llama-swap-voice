package recordings

import (
	"errors"
	"fmt"
	"slices"
)

// Validation is what a reviewer has said about a recording's transcript.
type Validation int

const (
	// Unverified means nobody has judged the transcript.
	Unverified Validation = iota
	// Accepted means the transcript is what was said.
	Accepted
	// Corrected means the transcript is wrong and CorrectText is what was said.
	Corrected
)

// validationNames are the metadata spellings of each Validation.
var validationNames = [...]string{Unverified: "unverified", Accepted: "accepted", Corrected: "corrected"}

// MarshalText writes the metadata spelling of v.
func (v Validation) MarshalText() ([]byte, error) {
	if v < Unverified || v > Corrected {
		return nil, fmt.Errorf("unknown validation %d", v)
	}
	return []byte(validationNames[v]), nil
}

// UnmarshalText reads a metadata spelling and refuses any other.
func (v *Validation) UnmarshalText(text []byte) error {
	at := slices.Index(validationNames[:], string(text))
	if at < 0 {
		return fmt.Errorf("unknown validation %q", text)
	}
	*v = Validation(at)
	return nil
}

// Verdict is the validation an Edit asks for.
type Verdict int

const (
	// NoVerdict leaves the validation as it is.
	NoVerdict Verdict = iota
	// Accept says the transcript is what was said.
	Accept
	// Correct says Edit.CorrectText, which may not be empty, is what was said.
	Correct
	// MarkNonSpeech says nobody spoke, so the expected text is empty.
	MarkNonSpeech
	// ClearNonSpeech withdraws a non-speech assessment and leaves the
	// recording unverified.
	ClearNonSpeech
)

// Confirmation consents to an edit that discards speaker assignments.
type Confirmation int

const (
	// Unconfirmed refuses an edit that would discard speakers.
	Unconfirmed Confirmation = iota
	// ConfirmClearSpeakers lets a non-speech verdict clear the speakers.
	ConfirmClearSpeakers
)

// ErrUnconfirmed refuses a non-speech verdict on a recording with speakers
// until the edit confirms that they go.
var ErrUnconfirmed = errors.New("a recording marked as non-speech has no speakers: confirm that its speakers are removed")

// Edit is one explicit review of a recording. Each field is an instruction,
// and a zero field is none.
type Edit struct {
	Verdict Verdict
	// CorrectText is what was said; only Correct carries it.
	CorrectText    string
	AddSpeakers    []string
	RemoveSpeakers []string
	Confirm        Confirmation
}

// review is the part of a recording that reviews may change, with the
// transcript the domain judges against. It holds no persistence detail.
type review struct {
	transcript  string
	validation  Validation
	correctText string
	keep        bool
	// speakers are profile ids as stored, which may name deleted profiles.
	speakers []string
}

// liveProfile reports whether a profile id names a profile now.
type liveProfile func(id string) bool

// nonSpeech reports a validated empty expected text.
func (r *review) nonSpeech() bool {
	switch r.validation {
	case Accepted:
		return r.transcript == ""
	case Corrected:
		return r.correctText == ""
	default:
		return false
	}
}

// check refuses an edit that carries no instruction or breaks a bound. It
// needs no recording, so it runs before the store is locked.
func (e *Edit) check() error {
	if e.Verdict < NoVerdict || e.Verdict > ClearNonSpeech {
		return fmt.Errorf("%w: unknown verdict %d", ErrInvalid, e.Verdict)
	}
	if e.Confirm < Unconfirmed || e.Confirm > ConfirmClearSpeakers {
		return fmt.Errorf("%w: unknown confirmation %d", ErrInvalid, e.Confirm)
	}
	if e.Verdict == NoVerdict && len(e.AddSpeakers) == 0 && len(e.RemoveSpeakers) == 0 {
		return fmt.Errorf("%w: the edit asks for no change", ErrInvalid)
	}
	if err := e.checkCorrection(); err != nil {
		return err
	}
	if err := checkSpeakerIDs(e.AddSpeakers); err != nil {
		return err
	}
	if err := checkSpeakerIDs(e.RemoveSpeakers); err != nil {
		return err
	}
	for _, id := range e.AddSpeakers {
		if slices.Contains(e.RemoveSpeakers, id) {
			return fmt.Errorf("%w: the edit both adds and removes the speaker %q", ErrInvalid, id)
		}
	}
	return nil
}

// checkCorrection keeps correct text to Correct, where it must hold words:
// non-speech is its own verdict, so an empty field never asserts it.
func (e *Edit) checkCorrection() error {
	if e.Verdict != Correct {
		if e.CorrectText != "" {
			return fmt.Errorf("%w: only a correction carries correct text", ErrInvalid)
		}
		return nil
	}
	if e.CorrectText == "" {
		return fmt.Errorf("%w: a correction needs the words that were said; mark non-speech instead", ErrInvalid)
	}
	return checkCorrectText(e.CorrectText)
}

func checkSpeakerIDs(ids []string) error {
	if len(ids) > MaxProfiles {
		return fmt.Errorf("%w: an edit names at most %d speakers, got %d", ErrInvalid, MaxProfiles, len(ids))
	}
	for _, id := range ids {
		if !profileIDPattern.MatchString(id) {
			return fmt.Errorf("%w: %q is not a profile id", ErrInvalid, id)
		}
	}
	return nil
}

// apply returns the review after e, or an error and no change. Every edit is
// a direct annotation, so it keeps the recording.
func (e *Edit) apply(current review, live liveProfile) (review, error) {
	next := current
	if err := next.judge(e); err != nil {
		return review{}, err
	}

	next.speakers = slices.DeleteFunc(slices.Clone(current.speakers), func(id string) bool {
		return slices.Contains(e.RemoveSpeakers, id)
	})
	added, err := newSpeakers(next.speakers, e.AddSpeakers, live)
	if err != nil {
		return review{}, err
	}
	if len(added) > 0 && next.validation == Unverified {
		return review{}, fmt.Errorf("%w: validate the transcript before assigning a speaker", ErrInvalid)
	}
	if len(added) > 0 && next.nonSpeech() {
		return review{}, fmt.Errorf("%w: a recording marked as non-speech takes no speaker", ErrInvalid)
	}
	next.speakers = append(next.speakers, added...)

	// Only a verdict clears speakers. A speaker edit alone leaves a legacy
	// non-speech recording's other speakers as they were.
	if e.Verdict != NoVerdict && next.nonSpeech() && slices.ContainsFunc(next.speakers, live) {
		if e.Confirm != ConfirmClearSpeakers {
			return review{}, ErrUnconfirmed
		}
		next.speakers = []string{}
	}

	next.keep = true
	return next, nil
}

// judge applies the verdict of e. The caller has checked e.
func (r *review) judge(e *Edit) error {
	switch e.Verdict {
	case NoVerdict:
	case Accept:
		r.validation, r.correctText = Accepted, ""
	case Correct:
		r.validation, r.correctText = Corrected, e.CorrectText
		if e.CorrectText == r.transcript {
			r.validation, r.correctText = Accepted, ""
		}
	case MarkNonSpeech:
		r.validation, r.correctText = Corrected, ""
		if r.transcript == "" {
			r.validation = Accepted
		}
	case ClearNonSpeech:
		if !r.nonSpeech() {
			return fmt.Errorf("%w: the recording is not marked as non-speech", ErrInvalid)
		}
		r.validation, r.correctText = Unverified, ""
	}
	return nil
}

// newSpeakers returns the ids of add that assigned does not hold yet,
// without repeats, or ErrInvalid when one names no profile now.
func newSpeakers(assigned, add []string, live liveProfile) ([]string, error) {
	var added []string
	for _, id := range add {
		if !live(id) {
			return nil, fmt.Errorf("%w: no profile has the id %q", ErrInvalid, id)
		}
		if !slices.Contains(assigned, id) && !slices.Contains(added, id) {
			added = append(added, id)
		}
	}
	return added, nil
}

// apply is the unversioned facade's whole-form edit: profiles replace the
// speakers, a flag corrects and forces keep, and no flag withdraws a
// correction. It leaves an acceptance, which the form cannot show, alone.
// The caller has checked a and resolved profiles.
func (a *Annotation) apply(current review, profiles []string) review {
	next := current
	switch {
	case a.TranscriptionError:
		next.validation, next.correctText = Corrected, a.CorrectText
	case current.validation == Corrected:
		next.validation, next.correctText = Unverified, ""
	default:
		next.correctText = ""
	}
	next.keep = a.Keep || a.TranscriptionError
	next.speakers = profiles
	return next
}
