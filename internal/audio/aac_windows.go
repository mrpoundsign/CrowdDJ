//go:build windows

package audio

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"runtime"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	mfplatDLL = windows.NewLazySystemDLL("mfplat.dll")
	ole32DLL  = windows.NewLazySystemDLL("ole32.dll")

	procMFStartup              = mfplatDLL.NewProc("MFStartup")
	procMFShutdown             = mfplatDLL.NewProc("MFShutdown")
	procMFCreateMediaType      = mfplatDLL.NewProc("MFCreateMediaType")
	procMFCreateSample         = mfplatDLL.NewProc("MFCreateSample")
	procMFCreateMemoryBuffer   = mfplatDLL.NewProc("MFCreateMemoryBuffer")
	procCoCreateInstance       = ole32DLL.NewProc("CoCreateInstance")
)

const (
	mfVersion         = 0x00020070 // MF_VERSION (Win7+)
	mfStartupNosocket = 0x1
	clsctxInproc      = 0x1

	mftMessageNotifyBeginStreaming = 0x10000000
	mftOutputDataBufferNoSample    = 0x00000100
	mfETransformNeedMoreInput      = 0xC00D6D72
)

var (
	clsidCMSAACDecMFT = windows.GUID{Data1: 0x32D186A7, Data2: 0x218F, Data3: 0x4C75, Data4: [8]byte{0x88, 0x76, 0xDD, 0x77, 0x27, 0x3A, 0x89, 0x99}}
	iidIMFTransform   = windows.GUID{Data1: 0xBF94C121, Data2: 0x5B05, Data3: 0x4E6F, Data4: [8]byte{0x80, 0x00, 0xBA, 0x59, 0x89, 0x61, 0x41, 0x4D}}

	mfMTMajorType              = windows.GUID{Data1: 0x48EBA18E, Data2: 0xF8C9, Data3: 0x4687, Data4: [8]byte{0xBF, 0x11, 0x0A, 0x74, 0xC9, 0xF9, 0x6A, 0x8F}}
	mfMTSubtype                = windows.GUID{Data1: 0xF7E34C9A, Data2: 0x42E8, Data3: 0x4714, Data4: [8]byte{0xB7, 0x4B, 0xCB, 0x29, 0xD7, 0x2C, 0x35, 0xE5}}
	mfMTAudioNumChannels                 = windows.GUID{Data1: 0x37E48BF5, Data2: 0x645E, Data3: 0x4C5B, Data4: [8]byte{0x89, 0xDE, 0xAD, 0xA9, 0xE2, 0x9B, 0x69, 0x6A}}
	mfMTAudioSamplesPerSecond            = windows.GUID{Data1: 0x5FAEEAE7, Data2: 0x0290, Data3: 0x4C31, Data4: [8]byte{0x9E, 0x8A, 0xC5, 0x34, 0xF6, 0x8D, 0x9D, 0xBA}}
	mfMTAudioBitsPerSample               = windows.GUID{Data1: 0xF2DEB57F, Data2: 0x40FA, Data3: 0x4764, Data4: [8]byte{0xAA, 0x33, 0xED, 0x4F, 0x2D, 0x1F, 0xF6, 0x69}}
	mfMTAACPayloadType                   = windows.GUID{Data1: 0xBFBABE79, Data2: 0x7434, Data3: 0x4D1C, Data4: [8]byte{0x94, 0xF0, 0x72, 0xA3, 0xB9, 0xE1, 0x71, 0x88}}
	mfMTAACAudioProfileLevelIndication   = windows.GUID{Data1: 0x7632F0E6, Data2: 0x9538, Data3: 0x4D61, Data4: [8]byte{0xAC, 0xDA, 0xEA, 0x29, 0xC8, 0xC1, 0x44, 0x56}}
	mfMTUserData                         = windows.GUID{Data1: 0xB6BC765F, Data2: 0x4C3B, Data3: 0x40A4, Data4: [8]byte{0xBD, 0x51, 0x25, 0x35, 0xB6, 0x68, 0x06, 0xE2}}

	mfMediaTypeAudio   = windows.GUID{Data1: 0x73647561, Data2: 0x0000, Data3: 0x0010, Data4: [8]byte{0x80, 0x00, 0x00, 0xAA, 0x00, 0x38, 0x9B, 0x71}}
	mfAudioFormatAAC   = windows.GUID{Data1: 0x00001610, Data2: 0x0000, Data3: 0x0010, Data4: [8]byte{0x80, 0x00, 0x00, 0xAA, 0x00, 0x38, 0x9B, 0x71}}
	mfAudioFormatRawAAC = windows.GUID{Data1: 0x000000FF, Data2: 0x0000, Data3: 0x0010, Data4: [8]byte{0x80, 0x00, 0x00, 0xAA, 0x00, 0x38, 0x9B, 0x71}}
	mfAudioFormatFloat = windows.GUID{Data1: 0x00000003, Data2: 0x0000, Data3: 0x0010, Data4: [8]byte{0x80, 0x00, 0x00, 0xAA, 0x00, 0x38, 0x9B, 0x71}}
	mfAudioFormatPCM   = windows.GUID{Data1: 0x00000001, Data2: 0x0000, Data3: 0x0010, Data4: [8]byte{0x80, 0x00, 0x00, 0xAA, 0x00, 0x38, 0x9B, 0x71}}
)

type comObj struct {
	vtbl *[64]uintptr
}

func comRelease(p *comObj) {
	if p != nil {
		_, _, _ = syscall.SyscallN(p.vtbl[2], uintptr(unsafe.Pointer(p)))
	}
}

func mfSetGUID(attr *comObj, key *windows.GUID, val *windows.GUID) error {
	hr, _, _ := syscall.SyscallN(attr.vtbl[24], uintptr(unsafe.Pointer(attr)), uintptr(unsafe.Pointer(key)), uintptr(unsafe.Pointer(val)))
	if int32(hr) < 0 {
		return fmt.Errorf("IMFAttributes::SetGUID hr=0x%08X", uint32(hr))
	}
	return nil
}

func mfSetUINT32(attr *comObj, key *windows.GUID, val uint32) error {
	hr, _, _ := syscall.SyscallN(attr.vtbl[21], uintptr(unsafe.Pointer(attr)), uintptr(unsafe.Pointer(key)), uintptr(val))
	if int32(hr) < 0 {
		return fmt.Errorf("IMFAttributes::SetUINT32 hr=0x%08X", uint32(hr))
	}
	return nil
}

func mfSetBlob(attr *comObj, key *windows.GUID, data []byte) error {
	var ptr uintptr
	if len(data) > 0 {
		ptr = uintptr(unsafe.Pointer(&data[0]))
	}
	hr, _, _ := syscall.SyscallN(attr.vtbl[26], uintptr(unsafe.Pointer(attr)), uintptr(unsafe.Pointer(key)), ptr, uintptr(len(data)))
	if int32(hr) < 0 {
		return fmt.Errorf("IMFAttributes::SetBlob hr=0x%08X", uint32(hr))
	}
	return nil
}

func mfGetGUID(attr *comObj, key *windows.GUID) (windows.GUID, error) {
	var out windows.GUID
	hr, _, _ := syscall.SyscallN(attr.vtbl[10], uintptr(unsafe.Pointer(attr)), uintptr(unsafe.Pointer(key)), uintptr(unsafe.Pointer(&out)))
	if int32(hr) < 0 {
		return windows.GUID{}, fmt.Errorf("IMFAttributes::GetGUID hr=0x%08X", uint32(hr))
	}
	return out, nil
}

type mftOutputDataBuffer struct {
	dwStreamID uint32
	_          uint32 // padding on 64-bit before pointer
	pSample    *comObj
	dwStatus   uint32
	_          uint32
	pEvents    *comObj
}

type winAACDecoder struct {
	mft        *comObj
	outIsFloat bool
	mfStarted  bool
}

func newAACDecoder(sampleRate, channels int, asc []byte) (aacDecoder, error) {
	if sampleRate <= 0 {
		sampleRate = 44100
	}
	if channels <= 0 {
		channels = 2
	}

	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	comInited := false
	if err := windows.CoInitializeEx(0, windows.COINIT_APARTMENTTHREADED); err == nil || errors.Is(err, windows.Errno(windows.S_FALSE)) {
		comInited = true
	}
	if comInited {
		defer windows.CoUninitialize()
	}

	d := &winAACDecoder{}

	hr, _, _ := procMFStartup.Call(mfVersion, mfStartupNosocket)
	if int32(hr) < 0 {
		d.Close()
		return nil, fmt.Errorf("MFStartup failed: 0x%08X", uint32(hr))
	}
	d.mfStarted = true

	var mft *comObj
	hr, _, _ = procCoCreateInstance.Call(
		uintptr(unsafe.Pointer(&clsidCMSAACDecMFT)),
		0,
		clsctxInproc,
		uintptr(unsafe.Pointer(&iidIMFTransform)),
		uintptr(unsafe.Pointer(&mft)),
	)
	if int32(hr) < 0 || mft == nil {
		d.Close()
		return nil, fmt.Errorf("CoCreateInstance CMSAACDecMFT failed: 0x%08X", uint32(hr))
	}
	d.mft = mft

	var inType *comObj
	hr, _, _ = syscall.SyscallN(d.mft.vtbl[13], uintptr(unsafe.Pointer(d.mft)), 0, 0, uintptr(unsafe.Pointer(&inType)))
	if int32(hr) < 0 || inType == nil {
		hr, _, _ = procMFCreateMediaType.Call(uintptr(unsafe.Pointer(&inType)))
		if int32(hr) < 0 || inType == nil {
			d.Close()
			return nil, fmt.Errorf("MFCreateMediaType failed: 0x%08X", uint32(hr))
		}
	}
	defer comRelease(inType)

	if err := mfSetGUID(inType, &mfMTMajorType, &mfMediaTypeAudio); err != nil {
		d.Close()
		return nil, err
	}
	if err := mfSetGUID(inType, &mfMTSubtype, &mfAudioFormatAAC); err != nil {
		d.Close()
		return nil, err
	}
	if err := mfSetUINT32(inType, &mfMTAudioSamplesPerSecond, uint32(sampleRate)); err != nil {
		d.Close()
		return nil, err
	}
	if err := mfSetUINT32(inType, &mfMTAudioNumChannels, uint32(channels)); err != nil {
		d.Close()
		return nil, err
	}
	// PayloadType 0 = raw AAC frames (no ADTS header)
	if err := mfSetUINT32(inType, &mfMTAACPayloadType, 0); err != nil {
		d.Close()
		return nil, err
	}

	// Build 12-byte HEAACWAVEINFO prefix + AudioSpecificConfig
	userData := make([]byte, 12+len(asc))
	binary.LittleEndian.PutUint16(userData[2:4], 0xFE) // wAudioProfileLevelIndication: unspecified
	copy(userData[12:], asc)
	if err := mfSetBlob(inType, &mfMTUserData, userData); err != nil {
		d.Close()
		return nil, err
	}

	// Try MFAudioFormat_AAC (12-byte HEAACWAVEINFO + asc), then MFAudioFormat_RAW_AAC1 (raw asc).
	hr, _, _ = syscall.SyscallN(d.mft.vtbl[15], uintptr(unsafe.Pointer(d.mft)), 0, uintptr(unsafe.Pointer(inType)), 0)
	if int32(hr) < 0 {
		_ = mfSetGUID(inType, &mfMTSubtype, &mfAudioFormatRawAAC)
		_ = mfSetBlob(inType, &mfMTUserData, asc)
		hr, _, _ = syscall.SyscallN(d.mft.vtbl[15], uintptr(unsafe.Pointer(d.mft)), 0, uintptr(unsafe.Pointer(inType)), 0)
	}
	if int32(hr) < 0 {
		var avail *comObj
		hrAvail, _, _ := syscall.SyscallN(d.mft.vtbl[13], uintptr(unsafe.Pointer(d.mft)), 0, 0, uintptr(unsafe.Pointer(&avail)))
		var availSub windows.GUID
		if int32(hrAvail) >= 0 && avail != nil {
			availSub, _ = mfGetGUID(avail, &mfMTSubtype)
			comRelease(avail)
		}
		d.Close()
		return nil, fmt.Errorf("IMFTransform::SetInputType(sr=%d ch=%d asc=%x) failed: 0x%08X (availHr=0x%08X availSub=%v)", sampleRate, channels, asc, uint32(hr), uint32(hrAvail), availSub)
	}

	// Pick Float output type if available, else PCM
	var chosenOut *comObj
	for idx := uint32(0); idx < 16; idx++ {
		var cand *comObj
		hr, _, _ = syscall.SyscallN(d.mft.vtbl[14], uintptr(unsafe.Pointer(d.mft)), 0, uintptr(idx), uintptr(unsafe.Pointer(&cand)))
		if int32(hr) < 0 || cand == nil {
			break
		}
		sub, gErr := mfGetGUID(cand, &mfMTSubtype)
		if gErr == nil && sub == mfAudioFormatFloat {
			chosenOut = cand
			d.outIsFloat = true
			break
		}
		if gErr == nil && sub == mfAudioFormatPCM && chosenOut == nil {
			chosenOut = cand
			d.outIsFloat = false
		} else {
			comRelease(cand)
		}
	}
	if chosenOut == nil {
		d.Close()
		return nil, errors.New("no compatible PCM/Float output type from CMSAACDecMFT")
	}
	defer comRelease(chosenOut)

	// SetOutputType (vtable[16])
	hr, _, _ = syscall.SyscallN(d.mft.vtbl[16], uintptr(unsafe.Pointer(d.mft)), 0, uintptr(unsafe.Pointer(chosenOut)), 0)
	if int32(hr) < 0 {
		d.Close()
		return nil, fmt.Errorf("IMFTransform::SetOutputType failed: 0x%08X", uint32(hr))
	}

	// ProcessMessage(MFT_MESSAGE_NOTIFY_BEGIN_STREAMING) (vtable[23])
	_, _, _ = syscall.SyscallN(d.mft.vtbl[23], uintptr(unsafe.Pointer(d.mft)), mftMessageNotifyBeginStreaming, 0)

	return d, nil
}

func (d *winAACDecoder) DecodeFrame(frame []byte) ([]float32, error) {
	if len(frame) == 0 {
		return nil, nil
	}

	var buf *comObj
	hr, _, _ := procMFCreateMemoryBuffer.Call(uintptr(len(frame)), uintptr(unsafe.Pointer(&buf)))
	if int32(hr) < 0 || buf == nil {
		return nil, fmt.Errorf("MFCreateMemoryBuffer: 0x%08X", uint32(hr))
	}
	defer comRelease(buf)

	var dstPtr uintptr
	hr, _, _ = syscall.SyscallN(buf.vtbl[3], uintptr(unsafe.Pointer(buf)), uintptr(unsafe.Pointer(&dstPtr)), 0, 0)
	if int32(hr) < 0 || dstPtr == 0 {
		return nil, fmt.Errorf("IMFMediaBuffer::Lock: 0x%08X", uint32(hr))
	}
	copy(unsafe.Slice((*byte)(unsafe.Pointer(dstPtr)), len(frame)), frame)
	_, _, _ = syscall.SyscallN(buf.vtbl[4], uintptr(unsafe.Pointer(buf)))
	_, _, _ = syscall.SyscallN(buf.vtbl[6], uintptr(unsafe.Pointer(buf)), uintptr(len(frame)))

	var inSample *comObj
	hr, _, _ = procMFCreateSample.Call(uintptr(unsafe.Pointer(&inSample)))
	if int32(hr) < 0 || inSample == nil {
		return nil, fmt.Errorf("MFCreateSample: 0x%08X", uint32(hr))
	}
	defer comRelease(inSample)

	_, _, _ = syscall.SyscallN(inSample.vtbl[42], uintptr(unsafe.Pointer(inSample)), uintptr(unsafe.Pointer(buf)))

	// ProcessInput (vtable[24])
	hr, _, _ = syscall.SyscallN(d.mft.vtbl[24], uintptr(unsafe.Pointer(d.mft)), 0, uintptr(unsafe.Pointer(inSample)), 0)
	if int32(hr) < 0 {
		return nil, fmt.Errorf("ProcessInput: 0x%08X", uint32(hr))
	}

	var outPCM []float32
	for {
		var outSample *comObj
		hr, _, _ = procMFCreateSample.Call(uintptr(unsafe.Pointer(&outSample)))
		if int32(hr) < 0 || outSample == nil {
			break
		}
		var outBuf *comObj
		hr, _, _ = procMFCreateMemoryBuffer.Call(65536, uintptr(unsafe.Pointer(&outBuf)))
		if int32(hr) < 0 || outBuf == nil {
			comRelease(outSample)
			break
		}
		_, _, _ = syscall.SyscallN(outSample.vtbl[42], uintptr(unsafe.Pointer(outSample)), uintptr(unsafe.Pointer(outBuf)))
		comRelease(outBuf)

		odb := mftOutputDataBuffer{dwStreamID: 0, pSample: outSample}
		var status uint32
		// ProcessOutput (vtable[25])
		hr, _, _ = syscall.SyscallN(d.mft.vtbl[25], uintptr(unsafe.Pointer(d.mft)), 0, 1, uintptr(unsafe.Pointer(&odb)), uintptr(unsafe.Pointer(&status)))
		if uint32(hr) == mfETransformNeedMoreInput || int32(hr) < 0 {
			comRelease(outSample)
			break
		}

		var contig *comObj
		hr2, _, _ := syscall.SyscallN(outSample.vtbl[41], uintptr(unsafe.Pointer(outSample)), uintptr(unsafe.Pointer(&contig)))
		if int32(hr2) >= 0 && contig != nil {
			var pData uintptr
			var curLen uint32
			hr3, _, _ := syscall.SyscallN(contig.vtbl[3], uintptr(unsafe.Pointer(contig)), uintptr(unsafe.Pointer(&pData)), 0, uintptr(unsafe.Pointer(&curLen)))
			if int32(hr3) >= 0 && pData != 0 && curLen > 0 {
				raw := unsafe.Slice((*byte)(unsafe.Pointer(pData)), curLen)
				if d.outIsFloat {
					n := int(curLen) / 4
					for i := 0; i < n; i++ {
						bits := binary.LittleEndian.Uint32(raw[i*4 : i*4+4])
						outPCM = append(outPCM, math.Float32frombits(bits))
					}
				} else {
					n := int(curLen) / 2
					for i := 0; i < n; i++ {
						s := int16(binary.LittleEndian.Uint16(raw[i*2 : i*2+2]))
						outPCM = append(outPCM, float32(s)/32768.0)
					}
				}
				_, _, _ = syscall.SyscallN(contig.vtbl[4], uintptr(unsafe.Pointer(contig)))
			}
			comRelease(contig)
		}
		comRelease(outSample)
	}
	return outPCM, nil
}

func (d *winAACDecoder) Close() {
	if d.mft != nil {
		comRelease(d.mft)
		d.mft = nil
	}
	if d.mfStarted {
		_, _, _ = procMFShutdown.Call()
		d.mfStarted = false
	}
}
