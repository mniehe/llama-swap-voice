package openai

import (
	"fmt"
	"net/url"
	"strings"

	"github.com/mniehe/llama-swap-voice/internal/recordings"
)

// reviewEditOf translates one explicit form intent into one atomic domain edit.
func reviewEditOf(form url.Values) (recordings.Edit, error) {
	for key, values := range form {
		switch key {
		case "revision", "action", "correctText", "profile", "verdict", "confirm", "pad":
		default:
			return recordings.Edit{}, fmt.Errorf("unknown field %s", key)
		}
		if len(values) != 1 {
			return recordings.Edit{}, fmt.Errorf("give %s exactly once", key)
		}
	}
	action := form.Get("action")
	edit := recordings.Edit{}
	switch action {
	case "accept":
		edit.Verdict = recordings.Accept
	case "correct":
		edit.Verdict, edit.CorrectText = recordings.Correct, lineFeeds(form.Get("correctText"))
	case "mark-nonspeech":
		edit.Verdict = recordings.MarkNonSpeech
		if form.Get("confirm") == "true" {
			edit.Confirm = recordings.ConfirmClearSpeakers
		} else if form.Has("confirm") {
			return edit, fmt.Errorf("invalid confirmation")
		}
	case "clear-nonspeech":
		edit.Verdict = recordings.ClearNonSpeech
	case "add-speaker":
		edit.AddSpeakers = []string{form.Get("profile")}
		switch form.Get("verdict") {
		case "":
		case "accept":
			edit.Verdict = recordings.Accept
		case "correct":
			edit.Verdict, edit.CorrectText = recordings.Correct, lineFeeds(form.Get("correctText"))
		default:
			return edit, fmt.Errorf("invalid verdict")
		}
	case "remove-speaker":
		edit.RemoveSpeakers = []string{form.Get("profile")}
	default:
		return edit, fmt.Errorf("invalid action")
	}
	if edit.Verdict == recordings.Correct && strings.TrimSpace(edit.CorrectText) == "" {
		return recordings.Edit{}, fmt.Errorf("correction must contain non-whitespace text")
	}
	// Refuse unrelated fields rather than silently discarding another intent.
	for key := range form {
		allowed := key == "revision" || key == "action" || key == "pad" ||
			key == "correctText" && (action == "correct" || action == "add-speaker" && form.Get("verdict") == "correct") ||
			key == "profile" && (action == "add-speaker" || action == "remove-speaker") ||
			key == "verdict" && action == "add-speaker" || key == "confirm" && action == "mark-nonspeech"
		if !allowed {
			return recordings.Edit{}, fmt.Errorf("field %s is not valid for %s", key, action)
		}
	}
	return edit, nil
}
