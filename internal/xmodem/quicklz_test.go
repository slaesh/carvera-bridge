// SPDX-License-Identifier: GPL-3.0-or-later

package xmodem

import (
	"bytes"
	"encoding/binary"
	"errors"
	"testing"
)

func makeUncompressedQLZBlock(payload []byte) []byte {
	// QuickLZ long header (bit 1 = 1 => 9 bytes), uncompressed (bit 0 = 0), level 3 (bits 2..3 = 3).
	csize := uint32(9 + len(payload))
	blk := make([]byte, csize)
	blk[0] = 0x0E // 0b0000_1110: uncompressed + long header + level 3
	binary.LittleEndian.PutUint32(blk[1:5], csize)
	binary.LittleEndian.PutUint32(blk[5:9], uint32(len(payload)))
	copy(blk[9:], payload)
	return blk
}

func makeCarveraLZContainer(blocks ...[]byte) []byte {
	var buf bytes.Buffer
	for _, b := range blocks {
		var hdr [4]byte
		binary.BigEndian.PutUint32(hdr[:], uint32(len(b)))
		buf.Write(hdr[:])
		buf.Write(b)
	}
	// 2-byte trailing checksum expected by firmware loop.
	buf.Write([]byte{0x00, 0x00})
	return buf.Bytes()
}

func TestDecompressCarveraLZUncompressedBlocks(t *testing.T) {
	part1 := []byte("G90 G21\nG0 X10 Y20\n")
	part2 := []byte("G1 Z-1 F300\nM30\n")
	container := makeCarveraLZContainer(
		makeUncompressedQLZBlock(part1),
		makeUncompressedQLZBlock(part2),
	)

	got, err := DecompressCarveraLZ(container)
	if err != nil {
		t.Fatalf("DecompressCarveraLZ failed: %v", err)
	}
	want := append(append([]byte(nil), part1...), part2...)
	if !bytes.Equal(got, want) {
		t.Fatalf("mismatch: got %q want %q", got, want)
	}
}

func TestDecompressCarveraLZRejectsInvalidAndOversizedHeaders(t *testing.T) {
	// Too short
	if _, err := DecompressCarveraLZ([]byte{1, 2, 3}); !errors.Is(err, ErrNotCarveraLZ) {
		t.Fatalf("expected ErrNotCarveraLZ for short input, got %v", err)
	}

	// Crafted decompressed size exceeding maxQuickLZBlockSize
	bad := make([]byte, 16)
	bad[0] = 0x0F // compressed + long header + level 3
	binary.LittleEndian.PutUint32(bad[1:5], uint32(len(bad)))
	binary.LittleEndian.PutUint32(bad[5:9], uint32(maxQuickLZBlockSize+1))
	if _, err := DecompressCarveraLZ(makeCarveraLZContainer(bad)); !errors.Is(err, ErrNotCarveraLZ) {
		t.Fatalf("expected ErrNotCarveraLZ for oversized block header, got %v", err)
	}

	// Unsupported QuickLZ level (level 1)
	lvl1 := make([]byte, 16)
	lvl1[0] = 0x07 // compressed + long header + level 1
	binary.LittleEndian.PutUint32(lvl1[1:5], uint32(len(lvl1)))
	binary.LittleEndian.PutUint32(lvl1[5:9], 10)
	if _, err := decompressQuickLZBlock(lvl1); !errors.Is(err, ErrNotCarveraLZ) {
		t.Fatalf("expected ErrNotCarveraLZ for unsupported level, got %v", err)
	}

	// Truncated blockSize in container header
	trunc := []byte{0x00, 0x01, 0x00, 0x00, 0x0E, 0x00, 0x00, 0x00, 0x00, 0x00}
	if _, err := DecompressCarveraLZ(trunc); !errors.Is(err, ErrNotCarveraLZ) {
		t.Fatalf("expected ErrNotCarveraLZ for truncated container, got %v", err)
	}
}

func TestDecompressQuickLZCompressedLevel3Match(t *testing.T) {
	// Hand-encoded QuickLZ 1.5.0 Level 3 compressed block (short 3-byte header):
	// Decodes 16 bytes: "ABCDEF" + 3-byte match (offset=6, len=3 => "ABC") + "GHIJKLM"
	//
	// Control word (uint32 LE): (1<<31) | (1<<6)
	//   - bits 0..5 = 0 => 6 literal bytes ("ABCDEF")
	//   - bit 6     = 1 => match token fetch&3 == 0: (offset << 2) = (6 << 2) = 0x18 (offset=6, len=3)
	//   - bit 31    = 1 => sentinel so cword never hits 1 before the tail literals
	//   - remaining = 0 => tail literal bytes ("GHIJKLM")
	var stream []byte
	cword := make([]byte, 4)
	binary.LittleEndian.PutUint32(cword, (1<<31)|(1<<6))
	stream = append(stream, cword...)
	stream = append(stream, 'A', 'B', 'C', 'D', 'E', 'F')
	stream = append(stream, byte(6<<2)) // 1-byte match: offset=6, len=3
	stream = append(stream, 'G', 'H', 'I', 'J', 'K', 'L', 'M')

	blk := make([]byte, 3+len(stream))
	blk[0] = 0x0D // compressed (bit 0=1) | short hdr (bit 1=0) | level 3 (bits 2..3=3)
	blk[1] = byte(len(blk))
	blk[2] = 16 // decompressed length
	copy(blk[3:], stream)

	got, err := DecompressCarveraLZ(makeCarveraLZContainer(blk))
	if err != nil {
		t.Fatalf("DecompressCarveraLZ compressed match failed: %v", err)
	}
	want := []byte("ABCDEFABCGHIJKLM")
	if !bytes.Equal(got, want) {
		t.Fatalf("compressed match mismatch: got %q want %q", got, want)
	}
}
