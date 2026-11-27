package assets

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/png"
	"os"
	"testing"

	"golang.org/x/image/draw"
)

func TestAppIcon(t *testing.T) {
	if AppIcon == nil {
		t.Fatal("expected AppIcon to be non-nil")
	}
	if AppIcon.Name() != "icon.png" {
		t.Fatalf("expected resource name 'icon.png', got %s", AppIcon.Name())
	}
	if len(AppIcon.Content()) == 0 {
		t.Fatal("expected AppIcon content to be non-empty")
	}
}

func TestGenerateIco(t *testing.T) {
	srcImg, err := png.Decode(bytes.NewReader(iconPNG))
	if err != nil {
		t.Fatalf("failed to decode icon.png: %v", err)
	}

	sizes := []int{256, 128, 64, 48, 32, 24, 16}
	pngBuffers := make([][]byte, 0, len(sizes))

	for _, size := range sizes {
		dst := image.NewRGBA(image.Rect(0, 0, size, size))
		draw.CatmullRom.Scale(dst, dst.Bounds(), srcImg, srcImg.Bounds(), draw.Over, nil)
		var buf bytes.Buffer
		if err := png.Encode(&buf, dst); err != nil {
			t.Fatalf("failed to encode %dx%d png: %v", size, size, err)
		}
		pngBuffers = append(pngBuffers, buf.Bytes())
	}

	// Write ICO format
	var ico bytes.Buffer

	// ICONDIR header
	_ = binary.Write(&ico, binary.LittleEndian, uint16(0))           // Reserved
	_ = binary.Write(&ico, binary.LittleEndian, uint16(1))           // Type: 1 = ICO
	_ = binary.Write(&ico, binary.LittleEndian, uint16(len(sizes))) // Count

	offset := uint32(6 + 16*len(sizes))

	// ICONDIRENTRY list
	for i, size := range sizes {
		w := byte(size)
		if size >= 256 {
			w = 0
		}
		h := byte(size)
		if size >= 256 {
			h = 0
		}
		ico.WriteByte(w)                                                         // Width
		ico.WriteByte(h)                                                         // Height
		ico.WriteByte(0)                                                         // Color count
		ico.WriteByte(0)                                                         // Reserved
		_ = binary.Write(&ico, binary.LittleEndian, uint16(1))                       // Planes
		_ = binary.Write(&ico, binary.LittleEndian, uint16(32))                      // BitCount
		_ = binary.Write(&ico, binary.LittleEndian, uint32(len(pngBuffers[i])))      // BytesInRes
		_ = binary.Write(&ico, binary.LittleEndian, offset)                          // ImageOffset
		offset += uint32(len(pngBuffers[i]))
	}

	// PNG payloads
	for _, buf := range pngBuffers {
		ico.Write(buf)
	}

	icoPath := "icon.ico"
	if err := os.WriteFile(icoPath, ico.Bytes(), 0644); err != nil {
		t.Fatalf("failed to write %s: %v", icoPath, err)
	}

	info, err := os.Stat(icoPath)
	if err != nil {
		t.Fatalf("failed to stat %s: %v", icoPath, err)
	}
	t.Logf("generated %s with %d bytes, %d sizes", icoPath, info.Size(), len(sizes))
}
