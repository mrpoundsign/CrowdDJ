package audio

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// aacDecoder decodes raw AAC-LC frames (without ADTS headers) into interleaved float32 PCM.
type aacDecoder interface {
	DecodeFrame(frame []byte) ([]float32, error)
	Close()
}

type mp4TrackMeta struct {
	sampleRate        int
	channels          int
	audioSpecificCfg  []byte
	defaultSampleSize uint32
	sampleSizes       []uint32 // From stsz in non-fragmented MP4
}

// decodeMP4AAC demuxes a sequential MP4/M4A stream (fragmented or non-fragmented)
// and decodes AAC-LC frames into 48kHz stereo float32 PCM.
func decodeMP4AAC(ctx context.Context, r io.Reader, onSamples PCMCallback) error {
	var meta mp4TrackMeta
	var dec aacDecoder
	defer func() {
		if dec != nil {
			dec.Close()
		}
	}()

	var fragSampleSizes []uint32

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}

		boxType, payloadSize, err := readMP4BoxHeader(r)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return fmt.Errorf("read mp4 box: %w", err)
		}

		switch boxType {
		case "moov":
			if payloadSize > 64*1024*1024 {
				return fmt.Errorf("moov box too large: %d", payloadSize)
			}
			buf := make([]byte, payloadSize)
			if _, err := io.ReadFull(r, buf); err != nil {
				return fmt.Errorf("read moov: %w", err)
			}
			parseMoovBox(buf, &meta)
			if meta.sampleRate == 0 {
				meta.sampleRate = 44100
			}
			if meta.channels == 0 {
				meta.channels = 2
			}
			if len(meta.audioSpecificCfg) == 0 {
				meta.audioSpecificCfg = synthesizeAACLCConfig(meta.sampleRate, meta.channels)
			}
			if dec == nil {
				d, err := newAACDecoder(meta.sampleRate, meta.channels, meta.audioSpecificCfg)
				if err != nil {
					return err
				}
				dec = d
			}

		case "moof":
			if payloadSize > 16*1024*1024 {
				return fmt.Errorf("moof box too large: %d", payloadSize)
			}
			buf := make([]byte, payloadSize)
			if _, err := io.ReadFull(r, buf); err != nil {
				return fmt.Errorf("read moof: %w", err)
			}
			fragSampleSizes = parseMoofBox(buf, meta.defaultSampleSize)

		case "mdat":
			if dec == nil {
				// mdat encountered before moov; cannot decode without codec config
				return errors.New("mp4 mdat encountered before moov")
			}
			sizes := fragSampleSizes
			if len(sizes) == 0 {
				sizes = meta.sampleSizes
			}
			if len(sizes) == 0 {
				if err := skipBytes(r, payloadSize); err != nil {
					return err
				}
				continue
			}

			var consumed uint64
			for _, sz := range sizes {
				select {
				case <-ctx.Done():
					return ctx.Err()
				default:
				}
				if consumed+uint64(sz) > payloadSize {
					break
				}
				frame := make([]byte, sz)
				if _, err := io.ReadFull(r, frame); err != nil {
					return fmt.Errorf("read aac frame: %w", err)
				}
				consumed += uint64(sz)

				pcm, err := dec.DecodeFrame(frame)
				if err != nil || len(pcm) == 0 {
					continue
				}
				pcm48 := normalizeTo48kStereo(pcm, meta.sampleRate, meta.channels)
				if err := onSamples(pcm48); err != nil {
					return err
				}
			}
			if consumed < payloadSize {
				if err := skipBytes(r, payloadSize-consumed); err != nil {
					return err
				}
			}
			fragSampleSizes = nil

		default:
			if err := skipBytes(r, payloadSize); err != nil {
				return err
			}
		}
	}
}

func readMP4BoxHeader(r io.Reader) (string, uint64, error) {
	var hdr [8]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return "", 0, err
	}
	size32 := binary.BigEndian.Uint32(hdr[0:4])
	boxType := string(hdr[4:8])
	if size32 == 1 {
		var ext [8]byte
		if _, err := io.ReadFull(r, ext[:]); err != nil {
			return "", 0, err
		}
		size64 := binary.BigEndian.Uint64(ext[:])
		if size64 < 16 {
			return "", 0, fmt.Errorf("invalid 64-bit box size %d for %q", size64, boxType)
		}
		return boxType, size64 - 16, nil
	}
	if size32 < 8 {
		return "", 0, fmt.Errorf("invalid box size %d for %q", size32, boxType)
	}
	return boxType, uint64(size32) - 8, nil
}

func skipBytes(r io.Reader, n uint64) error {
	if n == 0 {
		return nil
	}
	_, err := io.CopyN(io.Discard, r, int64(n))
	return err
}

func iterMP4SubBoxes(data []byte, fn func(boxType string, payload []byte)) {
	offset := 0
	for offset+8 <= len(data) {
		size := int(binary.BigEndian.Uint32(data[offset : offset+4]))
		boxType := string(data[offset+4 : offset+8])
		hdrLen := 8
		if size == 1 && offset+16 <= len(data) {
			size = int(binary.BigEndian.Uint64(data[offset+8 : offset+16]))
			hdrLen = 16
		}
		if size < hdrLen || offset+size > len(data) {
			break
		}
		fn(boxType, data[offset+hdrLen:offset+size])
		offset += size
	}
}

func parseMoovBox(data []byte, meta *mp4TrackMeta) {
	iterMP4SubBoxes(data, func(boxType string, payload []byte) {
		switch boxType {
		case "trak", "mdia", "minf", "stbl", "mvex":
			parseMoovBox(payload, meta)
		case "trex":
			// FullBox (4) + track_ID (4) + default_sample_description_index (4) + default_sample_duration (4) + default_sample_size (4)
			if len(payload) >= 20 {
				meta.defaultSampleSize = binary.BigEndian.Uint32(payload[16:20])
			}
		case "stsd":
			// FullBox (4) + entry_count (4) + sample entries
			if len(payload) > 8 {
				iterMP4SubBoxes(payload[8:], func(entryType string, entryPayload []byte) {
					if entryType == "mp4a" && len(entryPayload) >= 28 {
						// AudioSampleEntry: reserved(6) + data_ref_idx(2) + reserved(8) + channels(2) + sampleSize(2) + predef(2) + reserved(2) + sampleRate(4, 16.16 fixed)
						ch := int(binary.BigEndian.Uint16(entryPayload[16:18]))
						sr := int(binary.BigEndian.Uint32(entryPayload[24:28]) >> 16)
						if ch > 0 {
							meta.channels = ch
						}
						if sr > 0 {
							meta.sampleRate = sr
						}
						iterMP4SubBoxes(entryPayload[28:], func(subType string, subPayload []byte) {
							if subType == "esds" && len(subPayload) > 4 {
								if asc := parseESDSAudioSpecificConfig(subPayload[4:]); len(asc) > 0 {
									meta.audioSpecificCfg = asc
								}
							}
						})
					}
				})
			}
		case "stsz":
			// FullBox (4) + sample_size (4) + sample_count (4) + [entry_size...]
			if len(payload) >= 12 {
				uniform := binary.BigEndian.Uint32(payload[4:8])
				count := int(binary.BigEndian.Uint32(payload[8:12]))
				if uniform > 0 && count > 0 {
					meta.sampleSizes = make([]uint32, count)
					for i := range meta.sampleSizes {
						meta.sampleSizes[i] = uniform
					}
				} else if count > 0 && len(payload) >= 12+count*4 {
					meta.sampleSizes = make([]uint32, count)
					for i := 0; i < count; i++ {
						meta.sampleSizes[i] = binary.BigEndian.Uint32(payload[12+i*4 : 16+i*4])
					}
				}
			}
		}
	})
}

// parseESDSAudioSpecificConfig walks ISO 14496-1 descriptors (0x03 -> 0x04 -> 0x05)
// inside an esds box payload to extract the DecoderSpecificInfo (AudioSpecificConfig).
func parseESDSAudioSpecificConfig(data []byte) []byte {
	readLen := func(b []byte, off int) (int, int, bool) {
		var length int
		for k := 0; k < 4 && off < len(b); k++ {
			v := b[off]
			off++
			length = (length << 7) | int(v&0x7F)
			if v&0x80 == 0 {
				return length, off, true
			}
		}
		return 0, off, false
	}

	off := 0
	for off+2 < len(data) {
		tag := data[off]
		off++
		descLen, nextOff, ok := readLen(data, off)
		if !ok || descLen <= 0 || nextOff+descLen > len(data) {
			break
		}
		switch tag {
		case 0x03: // ES_Descriptor: ES_ID(2) + flags(1) [+ optional fields]
			p := nextOff + 2
			if p >= nextOff+descLen {
				return nil
			}
			flags := data[p]
			p++
			if flags&0x80 != 0 {
				p += 2 // streamDependenceFlag -> dependsOn_ES_ID
			}
			if flags&0x40 != 0 && p < nextOff+descLen {
				urlLen := int(data[p])
				p += 1 + urlLen
			}
			if flags&0x20 != 0 {
				p += 2 // OCRstreamFlag -> OCR_ES_Id
			}
			off = p
		case 0x04: // DecoderConfigDescriptor: objectType(1) + streamType(1) + bufferSize(3) + maxBitrate(4) + avgBitrate(4) = 13 bytes
			off = nextOff + 13
		case 0x05: // DecoderSpecificInfo
			out := make([]byte, descLen)
			copy(out, data[nextOff:nextOff+descLen])
			return out
		default:
			off = nextOff + descLen
		}
	}
	return nil
}

// synthesizeAACLCConfig builds a 2-byte ISO 14496-3 AudioSpecificConfig for AAC-LC
// when an MP4 esds box omits or uses a non-standard DecoderSpecificInfo descriptor.
func synthesizeAACLCConfig(sampleRate, channels int) []byte {
	srIdx := 4 // 44100 Hz default
	switch sampleRate {
	case 96000:
		srIdx = 0
	case 88200:
		srIdx = 1
	case 64000:
		srIdx = 2
	case 48000:
		srIdx = 3
	case 44100:
		srIdx = 4
	case 32000:
		srIdx = 5
	case 24000:
		srIdx = 6
	case 22050:
		srIdx = 7
	case 16000:
		srIdx = 8
	}
	ch := channels
	if ch <= 0 || ch > 7 {
		ch = 2
	}
	// audioObjectType = 2 (AAC-LC, 5 bits) | samplingFrequencyIndex (4 bits) | channelConfiguration (4 bits) | 000
	b0 := byte((2 << 3) | ((srIdx >> 1) & 0x07))
	b1 := byte(((srIdx & 0x01) << 7) | ((ch & 0x0F) << 3))
	return []byte{b0, b1}
}

func parseMoofBox(data []byte, defaultSampleSize uint32) []uint32 {
	var sizes []uint32
	var trafDefaultSize = defaultSampleSize
	iterMP4SubBoxes(data, func(boxType string, payload []byte) {
		switch boxType {
		case "traf":
			s := parseMoofBox(payload, trafDefaultSize)
			sizes = append(sizes, s...)
		case "tfhd":
			if len(payload) >= 8 {
				flags := uint32(payload[1])<<16 | uint32(payload[2])<<8 | uint32(payload[3])
				off := 8
				if flags&0x000001 != 0 {
					off += 8 // base_data_offset
				}
				if flags&0x000002 != 0 {
					off += 4 // sample_description_index
				}
				if flags&0x000008 != 0 {
					off += 4 // default_sample_duration
				}
				if flags&0x000010 != 0 && off+4 <= len(payload) {
					trafDefaultSize = binary.BigEndian.Uint32(payload[off : off+4])
				}
			}
		case "trun":
			if len(payload) < 8 {
				return
			}
			flags := uint32(payload[1])<<16 | uint32(payload[2])<<8 | uint32(payload[3])
			count := int(binary.BigEndian.Uint32(payload[4:8]))
			off := 8
			if flags&0x000001 != 0 {
				off += 4 // data_offset
			}
			if flags&0x000004 != 0 {
				off += 4 // first_sample_flags
			}
			hasDuration := flags&0x000100 != 0
			hasSize := flags&0x000200 != 0
			hasFlags := flags&0x000400 != 0
			hasCTO := flags&0x000800 != 0

			for i := 0; i < count && off < len(payload); i++ {
				if hasDuration {
					off += 4
				}
				sz := trafDefaultSize
				if hasSize && off+4 <= len(payload) {
					sz = binary.BigEndian.Uint32(payload[off : off+4])
					off += 4
				}
				if hasFlags {
					off += 4
				}
				if hasCTO {
					off += 4
				}
				if sz > 0 {
					sizes = append(sizes, sz)
				}
			}
		}
	})
	return sizes
}

// normalizeTo48kStereo converts interleaved float32 PCM from srcRate/srcChannels to 48kHz stereo.
func normalizeTo48kStereo(pcm []float32, srcRate, srcChannels int) []float32 {
	if srcChannels <= 0 {
		srcChannels = 2
	}
	if srcRate <= 0 {
		srcRate = SampleRate
	}
	srcFrames := len(pcm) / srcChannels
	if srcFrames == 0 {
		return nil
	}

	// Fast path: already 48kHz stereo
	if srcRate == SampleRate && srcChannels == Channels {
		return pcm
	}

	// Convert to stereo frames at srcRate first
	stereo := make([]float32, srcFrames*2)
	for i := 0; i < srcFrames; i++ {
		l := pcm[i*srcChannels]
		r := l
		if srcChannels >= 2 {
			r = pcm[i*srcChannels+1]
		}
		stereo[i*2] = l
		stereo[i*2+1] = r
	}
	if srcRate == SampleRate {
		return stereo
	}

	// Linear resampling to 48kHz
	dstFrames := int(int64(srcFrames) * int64(SampleRate) / int64(srcRate))
	if dstFrames <= 0 {
		return nil
	}
	out := make([]float32, dstFrames*2)
	ratio := float64(srcRate) / float64(SampleRate)
	for i := 0; i < dstFrames; i++ {
		pos := float64(i) * ratio
		idx := int(pos)
		frac := float32(pos - float64(idx))
		if idx >= srcFrames-1 {
			out[i*2] = stereo[(srcFrames-1)*2]
			out[i*2+1] = stereo[(srcFrames-1)*2+1]
			continue
		}
		out[i*2] = stereo[idx*2]*(1-frac) + stereo[(idx+1)*2]*frac
		out[i*2+1] = stereo[idx*2+1]*(1-frac) + stereo[(idx+1)*2+1]*frac
	}
	return out
}
