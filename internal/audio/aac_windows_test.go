//go:build windows

package audio

import "testing"

func TestWinAACDecoderInit(t *testing.T) {
	dec, err := newAACDecoder(44100, 2, []byte{0x12, 0x10})
	if err != nil {
		t.Fatalf("newAACDecoder failed: %v", err)
	}
	defer dec.Close()
}
