package media

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

const (
	umpPartMediaHeader              uint32 = 20
	umpPartMedia                    uint32 = 21
	umpPartMediaEnd                 uint32 = 22
	umpPartNextRequestPolicy        uint32 = 35
	umpPartFormatInitMetadata       uint32 = 42
	umpPartSabrRedirect             uint32 = 43
	umpPartSabrError                uint32 = 44
	umpPartReloadPlayerResponse     uint32 = 46
	umpPartSabrContextUpdate        uint32 = 57
	umpPartStreamProtectionStatus   uint32 = 58
	umpPartSabrContextSendingPolicy uint32 = 59
	umpPartEndOfTrack               uint32 = 62

	maxUMPPartSize = 64 * 1024 * 1024

	protoWireVarint  uint8 = 0
	protoWireFixed64 uint8 = 1
	protoWireBytes   uint8 = 2
	protoWireFixed32 uint8 = 5

	enabledTrackTypeAudio int64 = 1

	sabrContextWriteKeepExisting int32 = 2
)

// readUMPVarInt reads YouTube's custom 1-to-5 byte UMP variable-length integer from br.
func readUMPVarInt(br *bufio.Reader) (uint32, error) {
	b0, err := br.ReadByte()
	if err != nil {
		return 0, err
	}
	switch {
	case b0 < 128:
		return uint32(b0), nil
	case b0 < 192:
		b1, err := br.ReadByte()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return 0, io.ErrUnexpectedEOF
			}
			return 0, err
		}
		return uint32(b0&0x3f) | (uint32(b1) << 6), nil
	case b0 < 224:
		var rest [2]byte
		if _, err := io.ReadFull(br, rest[:]); err != nil {
			return 0, err
		}
		return uint32(b0&0x1f) | (uint32(rest[0]) << 5) | (uint32(rest[1]) << 13), nil
	case b0 < 240:
		var rest [3]byte
		if _, err := io.ReadFull(br, rest[:]); err != nil {
			return 0, err
		}
		return uint32(b0&0x0f) | (uint32(rest[0]) << 4) | (uint32(rest[1]) << 12) | (uint32(rest[2]) << 20), nil
	default:
		var rest [4]byte
		if _, err := io.ReadFull(br, rest[:]); err != nil {
			return 0, err
		}
		return binary.LittleEndian.Uint32(rest[:]), nil
	}
}

// readUMPVarIntFromBytes decodes a UMP varint from a byte slice, returning value and bytes consumed.
func readUMPVarIntFromBytes(b []byte) (uint32, int, bool) {
	if len(b) == 0 {
		return 0, 0, false
	}
	b0 := b[0]
	switch {
	case b0 < 128:
		return uint32(b0), 1, true
	case b0 < 192:
		if len(b) < 2 {
			return 0, 0, false
		}
		return uint32(b0&0x3f) | (uint32(b[1]) << 6), 2, true
	case b0 < 224:
		if len(b) < 3 {
			return 0, 0, false
		}
		return uint32(b0&0x1f) | (uint32(b[1]) << 5) | (uint32(b[2]) << 13), 3, true
	case b0 < 240:
		if len(b) < 4 {
			return 0, 0, false
		}
		return uint32(b0&0x0f) | (uint32(b[1]) << 4) | (uint32(b[2]) << 12) | (uint32(b[3]) << 20), 4, true
	default:
		if len(b) < 5 {
			return 0, 0, false
		}
		return binary.LittleEndian.Uint32(b[1:5]), 5, true
	}
}

// parseUMPStream reads sequential (partType, partSize, payload) frames from r until clean EOF.
func parseUMPStream(r io.Reader, onPart func(partType uint32, payload []byte) error) error {
	br := bufio.NewReaderSize(r, 64*1024)
	for {
		partType, err := readUMPVarInt(br)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return fmt.Errorf("read ump part type: %w", err)
		}
		partSize, err := readUMPVarInt(br)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return io.ErrUnexpectedEOF
			}
			return fmt.Errorf("read ump part size: %w", err)
		}
		if partSize > maxUMPPartSize {
			return fmt.Errorf("ump part size too large: %d", partSize)
		}
		var payload []byte
		if partSize > 0 {
			payload = make([]byte, partSize)
			if _, err := io.ReadFull(br, payload); err != nil {
				return fmt.Errorf("read ump part payload (type=%d size=%d): %w", partType, partSize, err)
			}
		}
		if onPart != nil {
			if err := onPart(partType, payload); err != nil {
				return err
			}
		}
	}
}

func readProtoVarint(b []byte) (uint64, int, bool) {
	var v uint64
	for i := 0; i < len(b) && i < 10; i++ {
		c := b[i]
		v |= uint64(c&0x7F) << (7 * i)
		if c&0x80 == 0 {
			return v, i + 1, true
		}
	}
	return 0, 0, false
}

func walkProtoFields(data []byte, fn func(fieldNum uint32, wireType uint8, varint uint64, payload []byte, fullRaw []byte) error) error {
	off := 0
	for off < len(data) {
		fieldStart := off
		tag, n, ok := readProtoVarint(data[off:])
		if !ok || tag == 0 {
			return errors.New("invalid protobuf field tag")
		}
		off += n
		fieldNum := uint32(tag >> 3)
		wireType := uint8(tag & 0x07)

		var varint uint64
		var payload []byte
		switch wireType {
		case protoWireVarint:
			val, vn, vok := readProtoVarint(data[off:])
			if !vok {
				return fmt.Errorf("truncated varint for field %d", fieldNum)
			}
			varint = val
			off += vn
		case protoWireFixed64:
			if off+8 > len(data) {
				return fmt.Errorf("truncated fixed64 for field %d", fieldNum)
			}
			payload = data[off : off+8]
			off += 8
		case protoWireBytes:
			l, ln, lok := readProtoVarint(data[off:])
			if !lok || l > uint64(len(data)-off-ln) {
				return fmt.Errorf("truncated bytes for field %d", fieldNum)
			}
			off += ln
			payload = data[off : off+int(l)]
			off += int(l)
		case protoWireFixed32:
			if off+4 > len(data) {
				return fmt.Errorf("truncated fixed32 for field %d", fieldNum)
			}
			payload = data[off : off+4]
			off += 4
		default:
			return fmt.Errorf("unsupported protobuf wire type %d for field %d", wireType, fieldNum)
		}

		if err := fn(fieldNum, wireType, varint, payload, data[fieldStart:off]); err != nil {
			return err
		}
	}
	return nil
}

func appendProtoVarint(dst []byte, v uint64) []byte {
	for v >= 0x80 {
		dst = append(dst, byte(v)|0x80)
		v >>= 7
	}
	return append(dst, byte(v))
}

func appendProtoTag(dst []byte, fieldNum uint32, wireType uint8) []byte {
	return appendProtoVarint(dst, (uint64(fieldNum)<<3)|uint64(wireType))
}

func appendProtoVarintField(dst []byte, fieldNum uint32, v uint64) []byte {
	dst = appendProtoTag(dst, fieldNum, protoWireVarint)
	return appendProtoVarint(dst, v)
}

func appendProtoBytesField(dst []byte, fieldNum uint32, b []byte) []byte {
	dst = appendProtoTag(dst, fieldNum, protoWireBytes)
	dst = appendProtoVarint(dst, uint64(len(b)))
	return append(dst, b...)
}

func appendProtoStringField(dst []byte, fieldNum uint32, s string) []byte {
	dst = appendProtoTag(dst, fieldNum, protoWireBytes)
	dst = appendProtoVarint(dst, uint64(len(s)))
	return append(dst, s...)
}

type sabrFormatID struct {
	Itag         int32
	LastModified uint64
	XTags        string
}

func (f sabrFormatID) encode() []byte {
	var out []byte
	if f.Itag != 0 {
		out = appendProtoVarintField(out, 1, uint64(uint32(f.Itag)))
	}
	if f.LastModified != 0 {
		out = appendProtoVarintField(out, 2, f.LastModified)
	}
	if f.XTags != "" {
		out = appendProtoStringField(out, 3, f.XTags)
	}
	return out
}

func decodeFormatID(data []byte) (sabrFormatID, error) {
	var fid sabrFormatID
	err := walkProtoFields(data, func(fieldNum uint32, wireType uint8, varint uint64, payload, _ []byte) error {
		switch fieldNum {
		case 1:
			if wireType == protoWireVarint {
				fid.Itag = int32(varint)
			}
		case 2:
			if wireType == protoWireVarint {
				fid.LastModified = varint
			}
		case 3:
			if wireType == protoWireBytes {
				fid.XTags = string(payload)
			}
		}
		return nil
	})
	return fid, err
}

type sabrTimeRange struct {
	StartTicks    int64
	DurationTicks int64
	Timescale     int32
}

func (tr sabrTimeRange) encode() []byte {
	var out []byte
	out = appendProtoVarintField(out, 1, uint64(tr.StartTicks))
	out = appendProtoVarintField(out, 2, uint64(tr.DurationTicks))
	out = appendProtoVarintField(out, 3, uint64(uint32(tr.Timescale)))
	return out
}

func decodeTimeRange(data []byte) (sabrTimeRange, error) {
	var tr sabrTimeRange
	err := walkProtoFields(data, func(fieldNum uint32, wireType uint8, varint uint64, _ []byte, _ []byte) error {
		if wireType != protoWireVarint {
			return nil
		}
		switch fieldNum {
		case 1:
			tr.StartTicks = int64(varint)
		case 2:
			tr.DurationTicks = int64(varint)
		case 3:
			tr.Timescale = int32(varint)
		}
		return nil
	})
	return tr, err
}

type sabrBufferedRange struct {
	FormatID          sabrFormatID
	StartTimeMs       int64
	DurationMs        int64
	StartSegmentIndex int32
	EndSegmentIndex   int32
}

func (br sabrBufferedRange) encode() []byte {
	var out []byte
	out = appendProtoBytesField(out, 1, br.FormatID.encode())
	out = appendProtoVarintField(out, 2, uint64(br.StartTimeMs))
	out = appendProtoVarintField(out, 3, uint64(br.DurationMs))
	out = appendProtoVarintField(out, 4, uint64(uint32(br.StartSegmentIndex)))
	out = appendProtoVarintField(out, 5, uint64(uint32(br.EndSegmentIndex)))
	tr := sabrTimeRange{
		StartTicks:    br.StartTimeMs,
		DurationTicks: br.DurationMs,
		Timescale:     1000,
	}
	out = appendProtoBytesField(out, 6, tr.encode())
	return out
}

type sabrFormatInitMetadata struct {
	VideoID          string
	FormatID         sabrFormatID
	EndTimeMs        int64
	EndSegmentNum    int32
	MimeType         string
	EndTimeTicks     int64
	EndTimeTimescale int32
}

func decodeFormatInitMetadata(data []byte) (sabrFormatInitMetadata, error) {
	var meta sabrFormatInitMetadata
	err := walkProtoFields(data, func(fieldNum uint32, wireType uint8, varint uint64, payload, _ []byte) error {
		switch fieldNum {
		case 1:
			if wireType == protoWireBytes {
				meta.VideoID = string(payload)
			}
		case 2:
			if wireType == protoWireBytes {
				fid, err := decodeFormatID(payload)
				if err != nil {
					return err
				}
				meta.FormatID = fid
			}
		case 3:
			if wireType == protoWireVarint {
				meta.EndTimeMs = int64(varint)
			}
		case 4:
			if wireType == protoWireVarint {
				meta.EndSegmentNum = int32(varint)
			}
		case 5:
			if wireType == protoWireBytes {
				meta.MimeType = string(payload)
			}
		case 9:
			if wireType == protoWireVarint {
				meta.EndTimeTicks = int64(varint)
			}
		case 10:
			if wireType == protoWireVarint {
				meta.EndTimeTimescale = int32(varint)
			}
		}
		return nil
	})
	return meta, err
}

type sabrMediaHeader struct {
	HeaderID           uint32
	VideoID            string
	Itag               int32
	LMT                uint64
	XTags              string
	IsInitSegment      bool
	SegmentNum         int32
	StartMs            int64
	DurationMs         int64
	FormatID           sabrFormatID
	SegmentLengthBytes int64
	TimeRange          sabrTimeRange
	HasTimeRange       bool
}

func decodeMediaHeader(data []byte) (sabrMediaHeader, error) {
	var mh sabrMediaHeader
	err := walkProtoFields(data, func(fieldNum uint32, wireType uint8, varint uint64, payload, _ []byte) error {
		switch fieldNum {
		case 1:
			if wireType == protoWireVarint {
				mh.HeaderID = uint32(varint)
			}
		case 2:
			if wireType == protoWireBytes {
				mh.VideoID = string(payload)
			}
		case 3:
			if wireType == protoWireVarint {
				mh.Itag = int32(varint)
			}
		case 4:
			if wireType == protoWireVarint {
				mh.LMT = varint
			}
		case 5:
			if wireType == protoWireBytes {
				mh.XTags = string(payload)
			}
		case 8:
			if wireType == protoWireVarint {
				mh.IsInitSegment = varint != 0
			}
		case 9:
			if wireType == protoWireVarint {
				mh.SegmentNum = int32(varint)
			}
		case 11:
			if wireType == protoWireVarint {
				mh.StartMs = int64(varint)
			}
		case 12:
			if wireType == protoWireVarint {
				mh.DurationMs = int64(varint)
			}
		case 13:
			if wireType == protoWireBytes {
				fid, err := decodeFormatID(payload)
				if err != nil {
					return err
				}
				mh.FormatID = fid
			}
		case 14:
			if wireType == protoWireVarint {
				mh.SegmentLengthBytes = int64(varint)
			}
		case 15:
			if wireType == protoWireBytes {
				tr, err := decodeTimeRange(payload)
				if err != nil {
					return err
				}
				mh.TimeRange = tr
				mh.HasTimeRange = true
			}
		}
		return nil
	})
	return mh, err
}

func (mh sabrMediaHeader) effectiveItag() int32 {
	if mh.FormatID.Itag != 0 {
		return mh.FormatID.Itag
	}
	return mh.Itag
}

func (mh sabrMediaHeader) effectiveXTags() string {
	if mh.FormatID.XTags != "" {
		return mh.FormatID.XTags
	}
	return mh.XTags
}

func (mh sabrMediaHeader) effectiveStartMs() int64 {
	if mh.StartMs > 0 {
		return mh.StartMs
	}
	if mh.HasTimeRange && mh.TimeRange.StartTicks > 0 && mh.TimeRange.Timescale > 0 {
		return (mh.TimeRange.StartTicks * 1000) / int64(mh.TimeRange.Timescale)
	}
	return 0
}

func (mh sabrMediaHeader) effectiveDurationMs() int64 {
	if mh.DurationMs > 0 {
		return mh.DurationMs
	}
	if mh.HasTimeRange && mh.TimeRange.DurationTicks > 0 && mh.TimeRange.Timescale > 0 {
		num := mh.TimeRange.DurationTicks * 1000
		den := int64(mh.TimeRange.Timescale)
		return (num + den - 1) / den
	}
	return 0
}

type sabrNextRequestPolicy struct {
	BackoffTimeMs  int32
	PlaybackCookie []byte
}

func decodeNextRequestPolicy(data []byte) (sabrNextRequestPolicy, error) {
	var p sabrNextRequestPolicy
	err := walkProtoFields(data, func(fieldNum uint32, wireType uint8, varint uint64, payload, _ []byte) error {
		switch fieldNum {
		case 4:
			if wireType == protoWireVarint {
				p.BackoffTimeMs = int32(varint)
			}
		case 7:
			if wireType == protoWireBytes {
				p.PlaybackCookie = append([]byte(nil), payload...)
			}
		}
		return nil
	})
	return p, err
}

func decodeSabrRedirect(data []byte) (string, error) {
	var redirectURL string
	err := walkProtoFields(data, func(fieldNum uint32, wireType uint8, _ uint64, payload, _ []byte) error {
		if fieldNum == 1 && wireType == protoWireBytes {
			redirectURL = string(payload)
		}
		return nil
	})
	return redirectURL, err
}

type sabrErrorPart struct {
	Type string
	Code int32
}

func decodeSabrError(data []byte) (sabrErrorPart, error) {
	var se sabrErrorPart
	err := walkProtoFields(data, func(fieldNum uint32, wireType uint8, varint uint64, payload, _ []byte) error {
		switch fieldNum {
		case 1:
			if wireType == protoWireBytes {
				se.Type = string(payload)
			}
		case 2:
			if wireType == protoWireVarint {
				se.Code = int32(varint)
			}
		}
		return nil
	})
	return se, err
}

type sabrContextUpdate struct {
	Type          int32
	Value         []byte
	SendByDefault bool
	WritePolicy   int32
}

func decodeSabrContextUpdate(data []byte) (sabrContextUpdate, error) {
	var cu sabrContextUpdate
	err := walkProtoFields(data, func(fieldNum uint32, wireType uint8, varint uint64, payload, _ []byte) error {
		switch fieldNum {
		case 1:
			if wireType == protoWireVarint {
				cu.Type = int32(varint)
			}
		case 3:
			if wireType == protoWireBytes {
				cu.Value = append([]byte(nil), payload...)
			}
		case 4:
			if wireType == protoWireVarint {
				cu.SendByDefault = varint != 0
			}
		case 5:
			if wireType == protoWireVarint {
				cu.WritePolicy = int32(varint)
			}
		}
		return nil
	})
	return cu, err
}

type sabrContextSendingPolicy struct {
	StartPolicy   []int32
	StopPolicy    []int32
	DiscardPolicy []int32
}

func decodeRepeatedInt32(dst *[]int32, wireType uint8, varint uint64, payload []byte) error {
	switch wireType {
	case protoWireVarint:
		*dst = append(*dst, int32(varint))
	case protoWireBytes:
		off := 0
		for off < len(payload) {
			v, n, ok := readProtoVarint(payload[off:])
			if !ok {
				return errors.New("truncated packed int32")
			}
			*dst = append(*dst, int32(v))
			off += n
		}
	}
	return nil
}

func decodeSabrContextSendingPolicy(data []byte) (sabrContextSendingPolicy, error) {
	var pol sabrContextSendingPolicy
	err := walkProtoFields(data, func(fieldNum uint32, wireType uint8, varint uint64, payload, _ []byte) error {
		switch fieldNum {
		case 1:
			return decodeRepeatedInt32(&pol.StartPolicy, wireType, varint, payload)
		case 2:
			return decodeRepeatedInt32(&pol.StopPolicy, wireType, varint, payload)
		case 3:
			return decodeRepeatedInt32(&pol.DiscardPolicy, wireType, varint, payload)
		}
		return nil
	})
	return pol, err
}

type sabrStreamProtectionStatus struct {
	Status     int32
	MaxRetries int32
}

func decodeStreamProtectionStatus(data []byte) (sabrStreamProtectionStatus, error) {
	var sps sabrStreamProtectionStatus
	err := walkProtoFields(data, func(fieldNum uint32, wireType uint8, varint uint64, _ []byte, _ []byte) error {
		if wireType != protoWireVarint {
			return nil
		}
		switch fieldNum {
		case 1:
			sps.Status = int32(varint)
		case 2:
			sps.MaxRetries = int32(varint)
		}
		return nil
	})
	return sps, err
}

type initialABRParts struct {
	baseClientAbrState     []byte
	ustreamerConfig        []byte
	selectedAudioFormatIDs []sabrFormatID
	baseStreamerContext    []byte
}

func extractInitialABRParts(raw []byte) initialABRParts {
	var parts initialABRParts
	if len(raw) == 0 {
		return parts
	}
	_ = walkProtoFields(raw, func(fieldNum uint32, wireType uint8, _ uint64, payload, _ []byte) error {
		if wireType != protoWireBytes {
			return nil
		}
		switch fieldNum {
		case 1:
			parts.baseClientAbrState = append([]byte(nil), payload...)
		case 5:
			parts.ustreamerConfig = append([]byte(nil), payload...)
		case 16:
			if fid, err := decodeFormatID(payload); err == nil && fid.Itag > 0 {
				parts.selectedAudioFormatIDs = append(parts.selectedAudioFormatIDs, fid)
			}
		case 19:
			parts.baseStreamerContext = append([]byte(nil), payload...)
		}
		return nil
	})
	return parts
}

type sabrRequestParams struct {
	BaseClientAbrState  []byte
	BaseStreamerContext []byte
	UstreamerConfig     []byte
	SelectedFormat      sabrFormatID
	InitFormat          *sabrFormatID
	BufferedRange       *sabrBufferedRange
	PlayerTimeMs        int64
	ElapsedWallTimeMs   int64
	BandwidthBps        int64
	AudioTrackID        string
	DRCEnabled          bool
	PlaybackCookie      []byte
	SabrContexts        []sabrContextUpdate
	UnsentSabrContexts  []int32
}

func buildSABRClientAbrState(p sabrRequestParams) []byte {
	var out []byte
	if len(p.BaseClientAbrState) > 0 {
		_ = walkProtoFields(p.BaseClientAbrState, func(fieldNum uint32, _ uint8, _ uint64, _, fullRaw []byte) error {
			switch fieldNum {
			case 23, 28, 29, 36, 39, 40, 46, 61, 69, 71:
				return nil
			default:
				out = append(out, fullRaw...)
				return nil
			}
		})
	}
	if p.BandwidthBps > 0 {
		out = appendProtoVarintField(out, 23, uint64(p.BandwidthBps))
	}
	out = appendProtoVarintField(out, 28, uint64(max(p.PlayerTimeMs, 0)))
	out = appendProtoVarintField(out, 29, uint64(max(p.ElapsedWallTimeMs, 0)))
	out = appendProtoVarintField(out, 36, uint64(max(p.ElapsedWallTimeMs, 0)))
	out = appendProtoVarintField(out, 39, uint64(max(p.ElapsedWallTimeMs, 0)))
	out = appendProtoVarintField(out, 40, uint64(enabledTrackTypeAudio))
	if p.DRCEnabled {
		out = appendProtoVarintField(out, 46, 1)
	}
	if p.AudioTrackID != "" {
		out = appendProtoStringField(out, 69, p.AudioTrackID)
	}
	out = appendProtoVarintField(out, 71, 1)
	return out
}

func buildSABRStreamerContext(p sabrRequestParams) []byte {
	var out []byte
	if len(p.BaseStreamerContext) > 0 {
		_ = walkProtoFields(p.BaseStreamerContext, func(fieldNum uint32, _ uint8, _ uint64, _, fullRaw []byte) error {
			switch fieldNum {
			case 3, 5, 6:
				return nil
			default:
				out = append(out, fullRaw...)
				return nil
			}
		})
	}
	if len(p.PlaybackCookie) > 0 {
		out = appendProtoBytesField(out, 3, p.PlaybackCookie)
	}
	for _, ctxUpdate := range p.SabrContexts {
		var sc []byte
		sc = appendProtoVarintField(sc, 1, uint64(uint32(ctxUpdate.Type)))
		sc = appendProtoBytesField(sc, 2, ctxUpdate.Value)
		out = appendProtoBytesField(out, 5, sc)
	}
	for _, unsentType := range p.UnsentSabrContexts {
		out = appendProtoVarintField(out, 6, uint64(uint32(unsentType)))
	}
	return out
}

func buildSABRRequest(p sabrRequestParams) []byte {
	var out []byte
	out = appendProtoBytesField(out, 1, buildSABRClientAbrState(p))
	if p.InitFormat != nil {
		out = appendProtoBytesField(out, 2, p.InitFormat.encode())
	}
	if p.BufferedRange != nil {
		out = appendProtoBytesField(out, 3, p.BufferedRange.encode())
	}
	if len(p.UstreamerConfig) > 0 {
		out = appendProtoBytesField(out, 5, p.UstreamerConfig)
	}
	if p.SelectedFormat.Itag > 0 {
		out = appendProtoBytesField(out, 16, p.SelectedFormat.encode())
	}
	if sc := buildSABRStreamerContext(p); len(sc) > 0 {
		out = appendProtoBytesField(out, 19, sc)
	}
	return out
}
