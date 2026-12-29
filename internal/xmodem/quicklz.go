// SPDX-License-Identifier: GPL-3.0-or-later
//
// QuickLZ 1.5.0 Level 3 decompressor ported from QuickLZ (C) 2006-2011
// Lasse Mikkel Reinhold, matching the framed container format used by
// Carvera Community Firmware (Player.cpp:decompress).

package xmodem

import (
	"encoding/binary"
	"errors"
	"fmt"
)

const (
	qlzMinOffset           = 2
	qlzUnconditionalMatch  = 6
	qlzUncompressedEnd     = 4
	qlzCwordLen            = 4
	carveraBlockHeaderSize = 4
	maxQuickLZBlockSize    = 16 << 20 // 16 MiB per block guard against crafted headers
	maxQuickLZOutputSize   = 64 << 20 // 64 MiB total output guard
)

var qlzBitLUT = [16]int{4, 0, 1, 0, 2, 0, 1, 0, 3, 0, 1, 0, 2, 0, 1, 0}

var ErrNotCarveraLZ = errors.New("data is not a valid Carvera QuickLZ stream")

func qlzHeaderSize(src []byte) int {
	if len(src) == 0 {
		return 0
	}
	if src[0]&2 == 2 {
		return 9
	}
	return 3
}

func qlzSizeDecompressed(src []byte) int {
	if len(src) < 3 {
		return 0
	}
	if src[0]&2 == 2 {
		if len(src) < 9 {
			return 0
		}
		return int(binary.LittleEndian.Uint32(src[5:9]))
	}
	return int(src[2])
}

func qlzSizeCompressed(src []byte) int {
	if len(src) < 3 {
		return 0
	}
	if src[0]&2 == 2 {
		if len(src) < 9 {
			return 0
		}
		return int(binary.LittleEndian.Uint32(src[1:5]))
	}
	return int(src[1])
}

// decompressQuickLZBlock decompresses a single QuickLZ 1.5.0 Level 3 block (no streaming buffer).
func decompressQuickLZBlock(source []byte) ([]byte, error) {
	hdr := qlzHeaderSize(source)
	if hdr == 0 || len(source) < hdr {
		return nil, ErrNotCarveraLZ
	}
	size := qlzSizeDecompressed(source)
	csize := qlzSizeCompressed(source)
	if size <= 0 || size > maxQuickLZBlockSize || csize <= hdr || csize > len(source) {
		return nil, ErrNotCarveraLZ
	}
	// Check uncompressed flag (bit 0 == 0)
	if source[0]&1 == 0 {
		if hdr+size > len(source) {
			return nil, ErrNotCarveraLZ
		}
		out := make([]byte, size)
		copy(out, source[hdr:hdr+size])
		return out, nil
	}
	// Verify level 3 bits ((source[0] >> 2) & 3) == 3
	if (source[0]>>2)&3 != 3 {
		return nil, fmt.Errorf("%w: unsupported QuickLZ level %d", ErrNotCarveraLZ, (source[0]>>2)&3)
	}

	dst := make([]byte, size)
	srcIdx := hdr
	dstIdx := 0
	lastDst := size - 1
	lastMatchStart := lastDst - qlzUnconditionalMatch - qlzUncompressedEnd
	lastSrc := csize - 1
	var cword uint32 = 1

	readU32 := func(idx int) uint32 {
		var b [4]byte
		for k := 0; k < 4 && idx+k < len(source); k++ {
			b[k] = source[idx+k]
		}
		return binary.LittleEndian.Uint32(b[:])
	}

	for {
		if cword == 1 {
			if srcIdx+qlzCwordLen-1 > lastSrc {
				return nil, ErrNotCarveraLZ
			}
			cword = readU32(srcIdx)
			srcIdx += qlzCwordLen
		}
		if srcIdx+3 > lastSrc && dstIdx <= lastMatchStart {
			return nil, ErrNotCarveraLZ
		}
		fetch := readU32(srcIdx)

		if cword&1 == 1 {
			cword >>= 1
			var offset, matchlen int
			switch {
			case fetch&3 == 0:
				offset = int((fetch & 0xff) >> 2)
				matchlen = 3
				srcIdx++
			case fetch&2 == 0:
				offset = int((fetch & 0xffff) >> 2)
				matchlen = 3
				srcIdx += 2
			case fetch&1 == 0:
				offset = int((fetch & 0xffff) >> 6)
				matchlen = int((fetch>>2)&15) + 3
				srcIdx += 2
			case fetch&127 != 3:
				offset = int((fetch >> 7) & 0x1ffff)
				matchlen = int((fetch>>2)&0x1f) + 2
				srcIdx += 3
			default:
				offset = int(fetch >> 15)
				matchlen = int((fetch>>7)&255) + 3
				srcIdx += 4
			}

			ref := dstIdx - offset
			if ref < 0 || ref > dstIdx-qlzMinOffset-1 {
				return nil, ErrNotCarveraLZ
			}
			if matchlen > lastDst-dstIdx-qlzUncompressedEnd+1 {
				return nil, ErrNotCarveraLZ
			}
			for k := 0; k < matchlen; k++ {
				dst[dstIdx+k] = dst[ref+k]
			}
			dstIdx += matchlen
		} else {
			if dstIdx < lastMatchStart {
				n := qlzBitLUT[cword&0xf]
				for k := 0; k < 4 && dstIdx+k < size && srcIdx+k < len(source); k++ {
					dst[dstIdx+k] = source[srcIdx+k]
				}
				cword >>= n
				dstIdx += n
				srcIdx += n
			} else {
				for dstIdx <= lastDst {
					if cword == 1 {
						srcIdx += qlzCwordLen
						cword = 1 << 31
					}
					if srcIdx > lastSrc {
						return nil, ErrNotCarveraLZ
					}
					dst[dstIdx] = source[srcIdx]
					dstIdx++
					srcIdx++
					cword >>= 1
				}
				return dst, nil
			}
		}
	}
}

// DecompressCarveraLZ decodes Carvera's framed QuickLZ 1.5.0 Level 3 container
// (`[uint32 BE blockSize][qlzBlock]...` + optional 2-byte trailing checksum),
// matching Carvera_Community_Firmware/src/modules/utils/player/Player.cpp:decompress.
func DecompressCarveraLZ(data []byte) ([]byte, error) {
	if len(data) < carveraBlockHeaderSize+5 {
		return nil, ErrNotCarveraLZ
	}
	var out []byte
	limit := len(data)
	// Firmware loops `for (i = 0; i < sfilesize - 2; i += 4 + blockSize)`
	if limit > 2 {
		limit -= 2
	}
	for i := 0; i < limit; {
		if i+carveraBlockHeaderSize > len(data) {
			break
		}
		blockSize := int(binary.BigEndian.Uint32(data[i : i+carveraBlockHeaderSize]))
		i += carveraBlockHeaderSize
		if blockSize <= 0 || i+blockSize > len(data) {
			return nil, ErrNotCarveraLZ
		}
		chunk, err := decompressQuickLZBlock(data[i : i+blockSize])
		if err != nil {
			return nil, err
		}
		if len(out)+len(chunk) > maxQuickLZOutputSize {
			return nil, ErrNotCarveraLZ
		}
		out = append(out, chunk...)
		i += blockSize
	}
	if len(out) == 0 {
		return nil, ErrNotCarveraLZ
	}
	return out, nil
}
