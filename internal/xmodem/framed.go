package xmodem

import (
	"bytes"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/slaesh/carvera-bridge/internal/protocol"
)

const (
	byteSOH byte = 0x01
	byteSTX byte = 0x02
	byteEOT byte = 0x04
	byteACK byte = 0x06
	byteNAK byte = 0x15
	byteCAN byte = 0x16
	byteCRC byte = 'C'

	chunkSize1K = 1024
	chunkSize8K = 8192
)

var (
	ErrCanceled   = errors.New("xmodem transfer canceled")
	ErrTimeout    = errors.New("xmodem timeout")
	ErrMD5Invalid = errors.New("xmodem md5 mismatch")
)

type IO interface {
	Read(p []byte) (int, error)
	Write(p []byte) (int, error)
	SetReadDeadline(t time.Time) error
}

func readExact(rw IO, n int, timeout time.Duration) ([]byte, error) {
	buf := make([]byte, n)
	got := 0
	deadline := time.Now().Add(timeout)
	for got < n {
		if err := rw.SetReadDeadline(deadline); err != nil {
			return nil, err
		}
		k, err := rw.Read(buf[got:])
		if k > 0 {
			got += k
			continue
		}
		if err != nil {
			return nil, err
		}
		if time.Now().After(deadline) {
			return nil, ErrTimeout
		}
	}
	return buf, nil
}

// frameReader preserves decoded frames when multiple Makera frames arrive in one Read call.
type frameReader struct {
	rw      IO
	dec     *protocol.FrameDecoder
	pending []protocol.Frame
	buf     []byte
}

func newFrameReader(rw IO) *frameReader {
	return &frameReader{
		rw:  rw,
		dec: protocol.NewFrameDecoder(),
		buf: make([]byte, 4096),
	}
}

func (fr *frameReader) next(timeout time.Duration) (protocol.Frame, error) {
	deadline := time.Now().Add(timeout)
	for {
		if len(fr.pending) > 0 {
			f := fr.pending[0]
			fr.pending = fr.pending[1:]
			return f, nil
		}
		if err := fr.rw.SetReadDeadline(deadline); err != nil {
			return protocol.Frame{}, err
		}
		n, err := fr.rw.Read(fr.buf)
		if n > 0 {
			for _, f := range fr.dec.Feed(fr.buf[:n]) {
				switch f.Type {
				case protocol.PTypeFileMD5, protocol.PTypeFileData, protocol.PTypeFileEnd, protocol.PTypeFileCan, protocol.PTypeFileRetry, protocol.PTypeFileView:
					fr.pending = append(fr.pending, f)
				}
			}
			if len(fr.pending) > 0 {
				continue
			}
		}
		if err != nil {
			return protocol.Frame{}, err
		}
		if time.Now().After(deadline) {
			return protocol.Frame{}, ErrTimeout
		}
	}
}

// SendFramed sends a byte slice using Makera's framed XMODEM protocol
// (PTYPE_FILE_MD5 -> PTYPE_FILE_DATA chunks -> PTYPE_FILE_END).
func SendFramed(rw IO, data []byte, onProgress func(sent, total int)) (string, error) {
	sum := md5.Sum(data)
	md5Hex := hex.EncodeToString(sum[:])

	// Send MD5 frame first
	if _, err := rw.Write(protocol.BuildFrame(protocol.PTypeFileMD5, []byte(md5Hex))); err != nil {
		return "", err
	}
	fr := newFrameReader(rw)
	if f, err := fr.next(5 * time.Second); err != nil {
		return "", err
	} else if f.Type == protocol.PTypeFileCan {
		return "", ErrCanceled
	}

	total := len(data)
	sent := 0
	seq := 1
	for sent < total || (total == 0 && seq == 1) {
		end := sent + chunkSize8K
		if end > total {
			end = total
		}
		chunk := data[sent:end]
		payload := make([]byte, 1+len(chunk))
		payload[0] = byte(seq & 0xFF)
		copy(payload[1:], chunk)

		var err error
		for retry := 0; retry < 10; retry++ {
			if _, err = rw.Write(protocol.BuildFrame(protocol.PTypeFileData, payload)); err != nil {
				return "", err
			}
			var ack protocol.Frame
			ack, err = fr.next(5 * time.Second)
			if err != nil {
				continue
			}
			if ack.Type == protocol.PTypeFileCan {
				return "", ErrCanceled
			}
			if ack.Type == protocol.PTypeFileRetry {
				continue
			}
			break
		}
		if err != nil {
			return "", fmt.Errorf("xmodem send chunk %d failed: %w", seq, err)
		}
		sent = end
		seq++
		if onProgress != nil {
			onProgress(sent, total)
		}
		if total == 0 {
			break
		}
	}

	if _, err := rw.Write(protocol.BuildFrame(protocol.PTypeFileEnd, []byte{byteEOT})); err != nil {
		return "", err
	}
	if _, err := fr.next(5 * time.Second); err != nil {
		return "", err
	}
	return md5Hex, nil
}

// RecvFramed receives a file using Makera's framed XMODEM protocol and writes it to dst.
func RecvFramed(rw IO, dst io.Writer, onProgress func(received int)) (int, string, error) {
	fr := newFrameReader(rw)
	if _, err := rw.Write(protocol.BuildFrame(protocol.PTypeFileView, []byte{byteCRC})); err != nil {
		return 0, "", err
	}

	h := md5.New()
	received := 0
	var expectedMD5 string
	for {
		f, err := fr.next(6 * time.Second)
		if err != nil {
			return received, "", err
		}
		switch f.Type {
		case protocol.PTypeFileMD5:
			expectedMD5 = string(bytes.TrimSpace(f.Payload))
			_, _ = rw.Write(protocol.BuildFrame(protocol.PTypeFileData, []byte{byteACK}))
		case protocol.PTypeFileData:
			data := f.Payload
			if len(data) == 0 {
				continue
			}
			if _, err := dst.Write(data); err != nil {
				return received, "", err
			}
			_, _ = h.Write(data)
			received += len(data)
			if onProgress != nil {
				onProgress(received)
			}
			_, _ = rw.Write(protocol.BuildFrame(protocol.PTypeFileData, []byte{byteACK}))
		case protocol.PTypeFileEnd:
			_, _ = rw.Write(protocol.BuildFrame(protocol.PTypeFileEnd, []byte{byteACK}))
			actualMD5 := hex.EncodeToString(h.Sum(nil))
			if expectedMD5 != "" && len(expectedMD5) == 32 && expectedMD5 != actualMD5 {
				return received, actualMD5, ErrMD5Invalid
			}
			return received, actualMD5, nil
		case protocol.PTypeFileCan:
			return received, "", ErrCanceled
		}
	}
}
