//go:build !windows

package audio

import "errors"

func newAACDecoder(_, _ int, _ []byte) (aacDecoder, error) {
	return nil, errors.New("AAC decoding is not yet implemented on this operating system")
}
