package audio

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"

	"github.com/tphakala/go-opus/oggopus"
	"github.com/tphakala/go-opus/opus"
)

// EBML / Matroska / WebM Element IDs.
const (
	idEBMLHeader   = 0x1A45DFA3
	idSegment      = 0x18538067
	idTracks       = 0x1654AE6B
	idTrackEntry   = 0xAE
	idTrackNumber  = 0xD7
	idTrackType    = 0x83
	idCodecID      = 0x86
	idCodecPrivate = 0x63A2
	idAudio        = 0xE1
	idChannels     = 0x9F
	idCluster      = 0x1F43B675
	idSimpleBlock  = 0xA3
	idBlockGroup   = 0xA0
	idBlock        = 0xA1

	trackTypeAudio = 2
	unknownSize    = -1
)

// PCMCallback receives interleaved 48kHz stereo float32 PCM samples.
type PCMCallback func(samples []float32) error

// IsSupportedContainerHeader reports whether header begins with a supported
// audio container magic sequence (WebM/Matroska, Ogg, WAV, or MP4/M4A).
func IsSupportedContainerHeader(header []byte) bool {
	if len(header) < 8 {
		return false
	}
	switch {
	case header[0] == 0x1A && header[1] == 0x45 && header[2] == 0xDF && header[3] == 0xA3:
		return true
	case string(header[:4]) == "OggS":
		return true
	case string(header[:4]) == "RIFF":
		return true
	case string(header[4:8]) == "ftyp" || string(header[4:8]) == "moov" || string(header[4:8]) == "moof" || string(header[4:8]) == "sidx":
		return true
	default:
		return false
	}
}

// DecodeAudioStream auto-detects the container format (WebM/Matroska Opus, Ogg Opus, WAV, or MP4/M4A AAC)
// from r and streams decoded 48kHz stereo float32 PCM frames to onSamples.
func DecodeAudioStream(ctx context.Context, r io.Reader, onSamples PCMCallback) error {
	var header [8]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return fmt.Errorf("read stream header: %w", err)
	}

	combined := io.MultiReader(bytes.NewReader(header[:]), r)

	switch {
	case header[0] == 0x1A && header[1] == 0x45 && header[2] == 0xDF && header[3] == 0xA3:
		return decodeWebMOpus(ctx, combined, onSamples)
	case string(header[:4]) == "OggS":
		return decodeOggOpus(ctx, combined, onSamples)
	case string(header[:4]) == "RIFF":
		return decodeWAV(ctx, combined, onSamples)
	case string(header[4:8]) == "ftyp" || string(header[4:8]) == "moov" || string(header[4:8]) == "moof" || string(header[4:8]) == "sidx":
		return decodeMP4AAC(ctx, combined, onSamples)
	default:
		return fmt.Errorf("unsupported audio container header: %x", header[:])
	}
}

// decodeOggOpus decodes an RFC 7845 Ogg Opus stream into 48kHz stereo float32 PCM.
func decodeOggOpus(ctx context.Context, r io.Reader, onSamples PCMCallback) error {
	dec, err := oggopus.NewDecoder(r)
	if err != nil {
		return fmt.Errorf("init oggopus decoder: %w", err)
	}

	channels := int(dec.Info().Channels)
	if channels < 1 {
		channels = 2
	}

	// Read 16-bit LE PCM in chunks
	buf := make([]byte, 8192)
	var leftover []byte

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}

		n, readErr := dec.Read(buf)
		if n > 0 {
			chunk := append(leftover, buf[:n]...)
			frameBytes := 2 * channels
			usable := (len(chunk) / frameBytes) * frameBytes
			leftover = append([]byte(nil), chunk[usable:]...)

			if usable > 0 {
				samples := pcm16ToStereoFloat32(chunk[:usable], channels)
				if err := onSamples(samples); err != nil {
					return err
				}
			}
		}

		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				return nil
			}
			return readErr
		}
	}
}

// decodeWAV decodes a standard 16-bit or 32-bit float PCM WAV stream into 48kHz stereo float32 PCM.
func decodeWAV(ctx context.Context, r io.Reader, onSamples PCMCallback) error {
	var riffHdr [12]byte
	if _, err := io.ReadFull(r, riffHdr[:]); err != nil {
		return fmt.Errorf("read wav header: %w", err)
	}
	if string(riffHdr[0:4]) != "RIFF" || string(riffHdr[8:12]) != "WAVE" {
		return errors.New("invalid WAVE header")
	}

	channels := 2
	bitsPerSample := 16
	audioFormat := 1 // 1 = PCM, 3 = IEEE float

	for {
		var chunkHdr [8]byte
		if _, err := io.ReadFull(r, chunkHdr[:]); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		chunkID := string(chunkHdr[0:4])
		chunkSize := int64(binary.LittleEndian.Uint32(chunkHdr[4:8]))

		switch chunkID {
		case "fmt ":
			fmtData := make([]byte, chunkSize)
			if _, err := io.ReadFull(r, fmtData); err != nil {
				return err
			}
			if len(fmtData) >= 16 {
				audioFormat = int(binary.LittleEndian.Uint16(fmtData[0:2]))
				channels = int(binary.LittleEndian.Uint16(fmtData[2:4]))
				bitsPerSample = int(binary.LittleEndian.Uint16(fmtData[14:16]))
			}
		case "data":
			buf := make([]byte, 8192)
			remaining := chunkSize
			for remaining > 0 {
				select {
				case <-ctx.Done():
					return ctx.Err()
				default:
				}
				toRead := int64(len(buf))
				if remaining < toRead {
					toRead = remaining
				}
				n, err := io.ReadFull(r, buf[:toRead])
				remaining -= int64(n)
				if n > 0 {
					if audioFormat == 3 && bitsPerSample == 32 {
						samples := pcmF32ToStereoFloat32(buf[:n], channels)
						if cbErr := onSamples(samples); cbErr != nil {
							return cbErr
						}
					} else {
						samples := pcm16ToStereoFloat32(buf[:n], channels)
						if cbErr := onSamples(samples); cbErr != nil {
							return cbErr
						}
					}
				}
				if err != nil {
					if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
						return nil
					}
					return err
				}
			}
			return nil
		default:
			if chunkSize > 0 {
				if _, err := io.CopyN(io.Discard, r, chunkSize); err != nil {
					return err
				}
			}
		}
	}
}

// webmDemuxState holds track configuration and the active Opus decoder while streaming a WebM container.
type webmDemuxState struct {
	audioTrackNum uint64
	channels      int
	preSkip       int
	gainScale     float32

	curTrackNum  uint64
	curTrackType uint64
	curCodecID   string
	curChannels  int
	curPrivate   []byte

	decoder *opus.Decoder
	pcmBuf  []int16
}

// decodeWebMOpus streams a WebM/Matroska container from r, demuxing the Opus audio track
// and decoding packets to 48kHz stereo float32 PCM samples.
func decodeWebMOpus(ctx context.Context, r io.Reader, onSamples PCMCallback) error {
	st := &webmDemuxState{
		channels:  2,
		gainScale: 1.0,
		pcmBuf:    make([]int16, 5760*2), // Max 120ms Opus frame at 48kHz stereo
	}

	err := st.parseElements(ctx, r, unknownSize, onSamples)
	if errors.Is(err, io.EOF) {
		return nil
	}
	return err
}

func (st *webmDemuxState) ensureDecoder() error {
	if st.decoder != nil {
		return nil
	}
	ch := st.channels
	if ch != 1 && ch != 2 {
		ch = 2
	}
	dec, err := opus.NewDecoder(SampleRate, ch)
	if err != nil {
		return fmt.Errorf("create opus decoder: %w", err)
	}
	st.decoder = dec
	st.channels = ch
	return nil
}

func (st *webmDemuxState) parseOpusHead(priv []byte) {
	// RFC 7845 OpusHead header:
	// 0..7: "OpusHead"
	// 8: Version (1)
	// 9: Channel count
	// 10..11: Pre-skip (uint16 LE)
	// 12..15: Input sample rate (uint32 LE)
	// 16..17: Output gain (int16 LE, Q7.8 dB)
	if len(priv) >= 18 && string(priv[:8]) == "OpusHead" {
		ch := int(priv[9])
		if ch == 1 || ch == 2 {
			st.channels = ch
		}
		st.preSkip = int(binary.LittleEndian.Uint16(priv[10:12]))
		gainDB := int16(binary.LittleEndian.Uint16(priv[16:18]))
		if gainDB != 0 {
			st.gainScale = float32(math.Pow(10.0, float64(gainDB)/(20.0*256.0)))
		}
	}
}

func (st *webmDemuxState) parseElements(ctx context.Context, r io.Reader, limit int64, onSamples PCMCallback) error {
	var bytesRead int64
	for limit == unknownSize || bytesRead < limit {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}

		elemID, idBytes, err := readEBMLID(r)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		bytesRead += int64(idBytes)

		dataSize, sizeBytes, err := readEBMLSize(r)
		if err != nil {
			return err
		}
		bytesRead += int64(sizeBytes)

		switch elemID {
		case idSegment, idTracks, idCluster, idBlockGroup, idAudio:
			if dataSize == unknownSize {
				if err := st.parseElements(ctx, r, unknownSize, onSamples); err != nil {
					return err
				}
			} else {
				lr := &io.LimitedReader{R: r, N: dataSize}
				if err := st.parseElements(ctx, lr, dataSize, onSamples); err != nil {
					return err
				}
				if lr.N > 0 {
					if _, err := io.CopyN(io.Discard, r, lr.N); err != nil {
						return err
					}
				}
				bytesRead += dataSize
			}

		case idTrackEntry:
			st.curTrackNum = 0
			st.curTrackType = 0
			st.curCodecID = ""
			st.curChannels = 2
			st.curPrivate = nil

			lr := &io.LimitedReader{R: r, N: dataSize}
			if err := st.parseElements(ctx, lr, dataSize, onSamples); err != nil {
				return err
			}
			if lr.N > 0 {
				if _, err := io.CopyN(io.Discard, r, lr.N); err != nil {
					return err
				}
			}
			bytesRead += dataSize

			if st.curTrackType == trackTypeAudio && (st.curCodecID == "A_OPUS" || st.audioTrackNum == 0) {
				st.audioTrackNum = st.curTrackNum
				if st.curChannels == 1 || st.curChannels == 2 {
					st.channels = st.curChannels
				}
				if len(st.curPrivate) > 0 {
					st.parseOpusHead(st.curPrivate)
				}
			}

		case idTrackNumber:
			val, err := readEBMLUint(r, int(dataSize))
			if err != nil {
				return err
			}
			st.curTrackNum = val
			bytesRead += dataSize

		case idTrackType:
			val, err := readEBMLUint(r, int(dataSize))
			if err != nil {
				return err
			}
			st.curTrackType = val
			bytesRead += dataSize

		case idChannels:
			val, err := readEBMLUint(r, int(dataSize))
			if err != nil {
				return err
			}
			st.curChannels = int(val)
			bytesRead += dataSize

		case idCodecID:
			buf := make([]byte, dataSize)
			if _, err := io.ReadFull(r, buf); err != nil {
				return err
			}
			st.curCodecID = string(bytes.TrimRight(buf, "\x00"))
			bytesRead += dataSize

		case idCodecPrivate:
			buf := make([]byte, dataSize)
			if _, err := io.ReadFull(r, buf); err != nil {
				return err
			}
			st.curPrivate = buf
			bytesRead += dataSize

		case idSimpleBlock, idBlock:
			if dataSize <= 0 || dataSize > 16*1024*1024 {
				if dataSize > 0 {
					if _, err := io.CopyN(io.Discard, r, dataSize); err != nil {
						return err
					}
					bytesRead += dataSize
				}
				continue
			}
			blockBuf := make([]byte, dataSize)
			if _, err := io.ReadFull(r, blockBuf); err != nil {
				return err
			}
			bytesRead += dataSize

			if err := st.handleBlock(blockBuf, onSamples); err != nil {
				return err
			}

		default:
			if dataSize > 0 {
				if _, err := io.CopyN(io.Discard, r, dataSize); err != nil {
					return err
				}
				bytesRead += dataSize
			}
		}
	}
	return nil
}

func (st *webmDemuxState) handleBlock(block []byte, onSamples PCMCallback) error {
	if len(block) < 4 {
		return nil
	}

	trackNum, vintLen, err := parseVINTFromSlice(block)
	if err != nil || len(block) < vintLen+3 {
		return nil
	}

	if st.audioTrackNum != 0 && trackNum != st.audioTrackNum {
		return nil
	}

	flags := block[vintLen+2]
	lacing := (flags >> 1) & 0x03
	payload := block[vintLen+3:]

	frames, err := extractLacedFrames(payload, lacing)
	if err != nil {
		return nil // skip malformed block
	}

	if err := st.ensureDecoder(); err != nil {
		return err
	}

	for _, frame := range frames {
		if len(frame) == 0 {
			continue
		}
		nPerCh, decErr := st.decoder.Decode(frame, st.pcmBuf)
		if decErr != nil || nPerCh <= 0 {
			continue
		}

		startSample := 0
		if st.preSkip > 0 {
			if st.preSkip >= nPerCh {
				st.preSkip -= nPerCh
				continue
			}
			startSample = st.preSkip
			st.preSkip = 0
		}

		validPerCh := nPerCh - startSample
		out := make([]float32, validPerCh*Channels)
		scale := st.gainScale / 32768.0

		if st.channels == 1 {
			for i := 0; i < validPerCh; i++ {
				s := float32(st.pcmBuf[startSample+i]) * scale
				out[i*2] = s
				out[i*2+1] = s
			}
		} else {
			base := startSample * 2
			for i := 0; i < validPerCh*2; i++ {
				out[i] = float32(st.pcmBuf[base+i]) * scale
			}
		}

		if err := onSamples(out); err != nil {
			return err
		}
	}

	return nil
}

func extractLacedFrames(payload []byte, lacing byte) ([][]byte, error) {
	if len(payload) == 0 {
		return nil, nil
	}
	switch lacing {
	case 0: // No lacing
		return [][]byte{payload}, nil

	case 1: // Xiph lacing
		numFrames := int(payload[0]) + 1
		pos := 1
		sizes := make([]int, numFrames)
		total := 0
		for i := 0; i < numFrames-1; i++ {
			sz := 0
			for {
				if pos >= len(payload) {
					return nil, errors.New("truncated xiph lace")
				}
				b := int(payload[pos])
				pos++
				sz += b
				if b < 255 {
					break
				}
			}
			sizes[i] = sz
			total += sz
		}
		if pos+total > len(payload) {
			return nil, errors.New("xiph lace exceeds payload")
		}
		sizes[numFrames-1] = len(payload) - pos - total
		return sliceFrames(payload[pos:], sizes), nil

	case 2: // Fixed-size lacing
		numFrames := int(payload[0]) + 1
		data := payload[1:]
		if len(data)%numFrames != 0 {
			return nil, errors.New("unaligned fixed lace")
		}
		fSize := len(data) / numFrames
		frames := make([][]byte, numFrames)
		for i := 0; i < numFrames; i++ {
			frames[i] = data[i*fSize : (i+1)*fSize]
		}
		return frames, nil

	case 3: // EBML lacing
		numFrames := int(payload[0]) + 1
		pos := 1
		sizes := make([]int, numFrames)
		firstSize, n, err := parseVINTFromSlice(payload[pos:])
		if err != nil {
			return nil, err
		}
		pos += n
		sizes[0] = int(firstSize)
		total := sizes[0]

		for i := 1; i < numFrames-1; i++ {
			delta, dn, err := parseSignedVINTFromSlice(payload[pos:])
			if err != nil {
				return nil, err
			}
			pos += dn
			sizes[i] = sizes[i-1] + int(delta)
			if sizes[i] < 0 {
				return nil, errors.New("negative ebml lace size")
			}
			total += sizes[i]
		}
		if pos+total > len(payload) {
			return nil, errors.New("ebml lace exceeds payload")
		}
		sizes[numFrames-1] = len(payload) - pos - total
		return sliceFrames(payload[pos:], sizes), nil
	}
	return nil, nil
}

func sliceFrames(data []byte, sizes []int) [][]byte {
	frames := make([][]byte, 0, len(sizes))
	offset := 0
	for _, sz := range sizes {
		if sz > 0 && offset+sz <= len(data) {
			frames = append(frames, data[offset:offset+sz])
			offset += sz
		}
	}
	return frames
}

func readEBMLID(r io.Reader) (uint64, int, error) {
	var b0 [1]byte
	if _, err := io.ReadFull(r, b0[:]); err != nil {
		return 0, 0, err
	}
	first := b0[0]
	if first == 0 {
		return 0, 1, errors.New("invalid EBML ID leading zero byte")
	}
	length := 1
	for mask := byte(0x80); mask != 0 && (first&mask) == 0; mask >>= 1 {
		length++
	}
	val := uint64(first)
	if length > 1 {
		rest := make([]byte, length-1)
		if _, err := io.ReadFull(r, rest); err != nil {
			return 0, 1, err
		}
		for _, b := range rest {
			val = (val << 8) | uint64(b)
		}
	}
	return val, length, nil
}

func readEBMLSize(r io.Reader) (int64, int, error) {
	var b0 [1]byte
	if _, err := io.ReadFull(r, b0[:]); err != nil {
		return 0, 0, err
	}
	first := b0[0]
	if first == 0 {
		return 0, 1, errors.New("invalid EBML size leading zero byte")
	}
	length := 1
	mask := byte(0x80)
	for mask != 0 && (first&mask) == 0 {
		length++
		mask >>= 1
	}
	val := uint64(first & ^mask)
	allOnes := uint64(first&^mask) == uint64(mask-1)

	if length > 1 {
		rest := make([]byte, length-1)
		if _, err := io.ReadFull(r, rest); err != nil {
			return 0, 1, err
		}
		for _, b := range rest {
			if b != 0xFF {
				allOnes = false
			}
			val = (val << 8) | uint64(b)
		}
	}
	if allOnes {
		return unknownSize, length, nil
	}
	return int64(val), length, nil
}

func readEBMLUint(r io.Reader, n int) (uint64, error) {
	if n <= 0 || n > 8 {
		if n > 8 {
			_, err := io.CopyN(io.Discard, r, int64(n))
			return 0, err
		}
		return 0, nil
	}
	buf := make([]byte, n)
	if _, err := io.ReadFull(r, buf); err != nil {
		return 0, err
	}
	var val uint64
	for _, b := range buf {
		val = (val << 8) | uint64(b)
	}
	return val, nil
}

func parseVINTFromSlice(data []byte) (uint64, int, error) {
	if len(data) == 0 || data[0] == 0 {
		return 0, 0, errors.New("invalid VINT")
	}
	first := data[0]
	length := 1
	mask := byte(0x80)
	for mask != 0 && (first&mask) == 0 {
		length++
		mask >>= 1
	}
	if len(data) < length {
		return 0, 0, errors.New("truncated VINT")
	}
	val := uint64(first & ^mask)
	for i := 1; i < length; i++ {
		val = (val << 8) | uint64(data[i])
	}
	return val, length, nil
}

func parseSignedVINTFromSlice(data []byte) (int64, int, error) {
	uval, length, err := parseVINTFromSlice(data)
	if err != nil {
		return 0, 0, err
	}
	bias := (int64(1) << uint(7*length-1)) - 1
	return int64(uval) - bias, length, nil
}

func pcm16ToStereoFloat32(pcmBytes []byte, channels int) []float32 {
	if channels < 1 {
		channels = 2
	}
	totalSamples := len(pcmBytes) / 2
	frames := totalSamples / channels
	out := make([]float32, frames*2)
	for f := 0; f < frames; f++ {
		if channels == 1 {
			s := int16(binary.LittleEndian.Uint16(pcmBytes[f*2 : f*2+2]))
			v := float32(s) / 32768.0
			out[f*2] = v
			out[f*2+1] = v
		} else {
			base := f * channels * 2
			l := int16(binary.LittleEndian.Uint16(pcmBytes[base : base+2]))
			r := int16(binary.LittleEndian.Uint16(pcmBytes[base+2 : base+4]))
			out[f*2] = float32(l) / 32768.0
			out[f*2+1] = float32(r) / 32768.0
		}
	}
	return out
}

func pcmF32ToStereoFloat32(pcmBytes []byte, channels int) []float32 {
	if channels < 1 {
		channels = 2
	}
	totalSamples := len(pcmBytes) / 4
	frames := totalSamples / channels
	out := make([]float32, frames*2)
	for f := 0; f < frames; f++ {
		if channels == 1 {
			bits := binary.LittleEndian.Uint32(pcmBytes[f*4 : f*4+4])
			v := math.Float32frombits(bits)
			out[f*2] = v
			out[f*2+1] = v
		} else {
			base := f * channels * 4
			lBits := binary.LittleEndian.Uint32(pcmBytes[base : base+4])
			rBits := binary.LittleEndian.Uint32(pcmBytes[base+4 : base+8])
			out[f*2] = math.Float32frombits(lBits)
			out[f*2+1] = math.Float32frombits(rBits)
		}
	}
	return out
}
