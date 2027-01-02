package audio

import (
	"bytes"
	"io"
)

const (
	replyTailMillis = 500
	replyTailBytes  = outputRate * outputChannels * outputSampleBytes * replyTailMillis / millisPerSecond
)

// ReplyTail returns the silence that ends a speech reply, as s16le 24 kHz
// mono samples. A reply may join several syntheses, so the entrypoint adds
// the tail once, after the last of them has ended without an error.
func ReplyTail() io.Reader {
	return bytes.NewReader(make([]byte, replyTailBytes))
}
