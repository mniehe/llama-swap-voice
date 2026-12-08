package audio

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"

	"github.com/pion/opus"
)

const (
	opusRate          = 48000
	opusTagsMagic     = "OpusTags"
	opusHeadBytes     = 19
	opusVersionByte   = 8
	opusChannelsByte  = 9
	opusPreSkipOffset = 10
	opusGainOffset    = 16
	opusMappingByte   = 18
	opusMajorVersion  = 0xF0
	opusMappingRTP    = 0
	opusGainQ8        = 256
	decibelsPerBel    = 20
	decibelBase       = 10

	// 120 ms at 48 kHz, the longest packet Opus allows.
	opusMaxPacketFrames = 5760

	// Ogg reserves -1, every bit set, for a page on which no packet ends, and
	// granule positions are signed, so a larger value is no position at all.
	noGranule  = math.MaxUint64
	maxGranule = math.MaxInt64

	// 48 kHz frames that make one 16 kHz output sample.
	opusFramesPerSample = opusRate / targetRate
)

type opusHead struct {
	channels int
	preSkip  int
	gain     float32
}

// opusStream trims the stream to what the encoder meant to play: the
// pre-skip comes off the front, and the end-of-stream page loses its padding
// only when the timeline is trusted. The first audio page's granule position
// must cover the frames decoded on it, since its origin is unknown; each later
// one must advance by exactly the frames its page decoded; none may exceed
// maxGranule. trusted turns false at the first position that breaks this, and
// never turns back. played counts the frames written after the pre-skip.
type opusStream struct {
	decoder  opus.Decoder
	head     opusHead
	pcm      []float32
	mono     []float32
	page     []float32
	granule  uint64
	headroom int
	skipping int
	ended    bool
	started  bool
	trusted  bool
	played   int
}

func decodeOpus(data []byte, out *normaliser) error {
	reader := newOggReader(data)
	head, err := readOpusHeaders(reader)
	if err != nil {
		return err
	}

	stream, err := newOpusStream(head)
	if err != nil {
		return err
	}

	if err := out.setRate(opusRate); err != nil {
		return err
	}

	for {
		page, err := reader.nextPage()
		if errors.Is(err, io.EOF) {
			return nil
		}

		if err != nil {
			return err
		}

		if err := stream.decodePage(page, out); err != nil {
			return err
		}
	}
}

func readOpusHeaders(reader *oggReader) (opusHead, error) {
	packets, err := headerPackets(reader)
	if err != nil {
		return opusHead{}, err
	}

	head, err := parseOpusHead(packets[0])
	if err != nil {
		return opusHead{}, err
	}

	if !bytes.HasPrefix(packets[1], []byte(opusTagsMagic)) {
		return opusHead{}, fmt.Errorf("%w: Opus stream lacks OpusTags", ErrCorrupt)
	}

	return head, nil
}

// OpusHead sits alone on the first page and OpusTags ends before the audio
// starts, so the first two packets are always the headers.
func headerPackets(reader *oggReader) ([][]byte, error) {
	const headerCount = 2

	var packets [][]byte
	for len(packets) < headerCount {
		page, err := reader.nextPage()
		if errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("%w: Opus stream ends inside its headers", ErrCorrupt)
		}

		if err != nil {
			return nil, err
		}
		packets = append(packets, page.packets...)
	}

	if len(packets) > headerCount {
		return nil, fmt.Errorf("%w: Opus audio shares a page with its headers", ErrCorrupt)
	}

	return packets, nil
}

func parseOpusHead(packet []byte) (opusHead, error) {
	if len(packet) < opusHeadBytes || !bytes.HasPrefix(packet, []byte(opusMagic)) {
		return opusHead{}, fmt.Errorf("%w: OpusHead is truncated", ErrCorrupt)
	}

	if packet[opusVersionByte]&opusMajorVersion != 0 {
		return opusHead{}, fmt.Errorf("%w: OpusHead version %d", ErrUnsupported, packet[opusVersionByte])
	}

	channels := int(packet[opusChannelsByte])
	if packet[opusMappingByte] != opusMappingRTP || channels < 1 || channels > maxChannels {
		return opusHead{}, fmt.Errorf("%w: Opus with %d channels in mapping family %d", ErrUnsupported, channels, packet[opusMappingByte])
	}

	gainQ8 := (int32(packet[opusGainOffset])<<16 | int32(packet[opusGainOffset+1])<<24) >> 16
	gain := math.Pow(decibelBase, float64(gainQ8)/opusGainQ8/decibelsPerBel)

	return opusHead{
		channels: channels,
		preSkip:  int(binary.LittleEndian.Uint16(packet[opusPreSkipOffset:])),
		gain:     float32(gain),
	}, nil
}

func newOpusStream(head opusHead) (*opusStream, error) {
	decoder, err := opus.NewDecoderWithOutput(opusRate, head.channels)
	if err != nil {
		return nil, corrupt(err)
	}

	return &opusStream{
		decoder:  decoder,
		head:     head,
		pcm:      make([]float32, opusMaxPacketFrames*head.channels),
		headroom: head.preSkip + opusMaxPacketFrames,
		skipping: head.preSkip,
		trusted:  true,
	}, nil
}

// decodePage decodes and emits one page. Granule positions are advisory:
// writers disagree on whether a page stamps its first or last sample, so no
// position is ever rejected or trusted to size the work. Every decoded frame
// is charged against the limit before any trimming, and a position is used
// only to trim the end-of-stream page of a stream whose positions all agree
// with the frames decoded.
func (s *opusStream) decodePage(page oggPackets, out *normaliser) error {
	if s.ended {
		return fmt.Errorf("%w: Ogg page after the end of the stream", ErrCorrupt)
	}
	s.ended = page.last

	// A page on which no packet ends decodes nothing, so the only position it
	// may carry is noGranule; any other breaks the timeline.
	if len(page.packets) == 0 {
		if page.granule != noGranule {
			s.trusted = false
		}
		return nil
	}

	if err := s.decodePackets(page.packets, out); err != nil {
		return err
	}

	kept := s.keptFrames(page, uint64(len(s.page)))
	s.started = true
	s.granule = page.granule

	return s.emit(out, kept)
}

// keptFrames returns how many of a page's decoded frames to keep. Every page
// but the last keeps them all and either confirms or breaks the trust in the
// timeline; a position above maxGranule always breaks it. The last keeps only
// as far as its granule position advances, when the timeline is trusted and
// that distance fits the page; a zero distance drops the page, as RFC 7845
// allows. Each subtraction follows a comparison that proves it cannot wrap.
func (s *opusStream) keptFrames(page oggPackets, decoded uint64) uint64 {
	previous := s.granule
	if page.granule > maxGranule {
		s.trusted = false
		return decoded
	}

	if !page.last {
		s.trusted = s.endStamped(previous, page.granule, decoded)
		return decoded
	}

	if !s.trusted || page.granule < previous || page.granule-previous > decoded {
		return decoded
	}

	return page.granule - previous
}

// endStamped reports whether the timeline stays trusted after a page that is
// not the last. The first page's position counts from an unknown origin, so
// it need only cover the frames decoded; each later one must advance by
// exactly the frames its page decoded.
func (s *opusStream) endStamped(previous, granule, decoded uint64) bool {
	if !s.started {
		return granule >= decoded
	}

	return s.trusted && granule > previous && granule-previous == decoded
}

func (s *opusStream) decodePackets(packets [][]byte, out *normaliser) error {
	for _, packet := range packets {
		var frames int
		err := guarded(func() error {
			var err error
			frames, err = s.decoder.DecodeToFloat32(packet, s.pcm)
			return err
		})
		if err != nil {
			return corrupt(err)
		}

		// Defensive: pion/opus rejects an empty packet itself, so the pinned
		// decoder never reaches this. A valid packet always holds at least
		// 2.5 ms, and an empty one would cost a decode while charging
		// nothing against the limit.
		if frames == 0 {
			return fmt.Errorf("%w: empty Opus packet", ErrCorrupt)
		}

		if err := out.charge(frames, s.headroom); err != nil {
			return err
		}

		s.mono = downmix(s.mono, s.pcm[:frames*s.head.channels], s.head.channels)
		s.page = append(s.page, s.mono...)
	}

	return nil
}

// emit writes the kept frames of the page past what remains of the pre-skip.
// When the trim would leave the stream too few frames for one output sample,
// while the whole page would give one, the whole page is kept: a granule that
// discards every sample of real audio is wrong about that audio.
func (s *opusStream) emit(out *normaliser, kept uint64) error {
	audio := s.page[:kept]
	if s.playable(len(audio)) < opusFramesPerSample && s.playable(len(s.page)) >= opusFramesPerSample {
		audio = s.page
	}
	s.page = s.page[:0]

	skipped := min(s.skipping, len(audio))
	s.skipping -= skipped
	audio = audio[skipped:]
	s.played += len(audio)

	for index := range audio {
		audio[index] *= s.head.gain
	}

	return out.write(audio)
}

// playable returns the frames the stream will have played once frames more
// of this page are written past what remains of the pre-skip.
func (s *opusStream) playable(frames int) int {
	return s.played + max(0, frames-s.skipping)
}
