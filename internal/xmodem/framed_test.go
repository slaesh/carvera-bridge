// SPDX-License-Identifier: GPL-3.0-or-later

package xmodem

import (
	"bytes"
	"crypto/md5"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/slaesh/carvera-bridge/internal/protocol"
)

type pipeIO struct {
	net.Conn
}

func newPipePair(t *testing.T) (*pipeIO, *pipeIO) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()
	acceptCh := make(chan net.Conn, 1)
	go func() {
		c, _ := ln.Accept()
		acceptCh <- c
	}()
	client, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	server := <-acceptCh
	if server == nil {
		_ = client.Close()
		t.Fatalf("accept failed")
	}
	t.Cleanup(func() {
		_ = client.Close()
		_ = server.Close()
	})
	return &pipeIO{client}, &pipeIO{server}
}

func readFrame(t *testing.T, rw IO, dec *protocol.FrameDecoder, buf []byte) protocol.Frame {
	t.Helper()
	_ = rw.SetReadDeadline(time.Now().Add(3 * time.Second))
	for {
		n, err := rw.Read(buf)
		if err != nil {
			t.Fatalf("readFrame error: %v", err)
		}
		if frames := dec.Feed(buf[:n]); len(frames) > 0 {
			return frames[0]
		}
	}
}

func TestSendFramedMultiPacketWithRetryAndProgress(t *testing.T) {
	host, fw := newPipePair(t)
	payload := bytes.Repeat([]byte("G1 X10.5 Y20.25 F300\n"), 60) // > 1200 B => 3 packets of 512 B
	wantSum := md5.Sum(payload)
	wantMD5 := hex.EncodeToString(wantSum[:])

	errCh := make(chan error, 1)
	go func() {
		dec := protocol.NewFrameDecoder()
		buf := make([]byte, 4096)

		// 1. Expect MD5 from host; send duplicate MD5 first, then VIEW.
		f := readFrame(t, fw, dec, buf)
		if f.Type != protocol.PTypeFileMD5 || string(f.Payload) != wantMD5 {
			errCh <- errors.New("unexpected initial MD5 frame")
			return
		}
		_, _ = fw.Write(protocol.BuildFrame(protocol.PTypeFileMD5, []byte(wantMD5)))
		_, _ = fw.Write(protocol.BuildFrame(protocol.PTypeFileView, nil))

		// 2. Expect VIEW(totalPackets, pktSize) (ignore any resent MD5 frame).
		for {
			f = readFrame(t, fw, dec, buf)
			if f.Type == protocol.PTypeFileMD5 {
				continue
			}
			break
		}
		if f.Type != protocol.PTypeFileView || len(f.Payload) != 6 {
			errCh <- errors.New("unexpected VIEW frame")
			return
		}
		totalPkts := binary.BigEndian.Uint32(f.Payload[0:4])
		pktSize := int(binary.BigEndian.Uint16(f.Payload[4:6]))

		// 3. Request seq 1..totalPkts; ask for retry once on seq 2.
		var received bytes.Buffer
		retried := false
		for seq := uint32(1); seq <= totalPkts; seq++ {
			var req [4]byte
			binary.BigEndian.PutUint32(req[:], seq)
			_, _ = fw.Write(protocol.BuildFrame(protocol.PTypeFileData, req[:]))
			f = readFrame(t, fw, dec, buf)
			if f.Type != protocol.PTypeFileData || binary.BigEndian.Uint32(f.Payload[0:4]) != seq {
				errCh <- errors.New("unexpected data frame")
				return
			}
			if seq == 2 && !retried {
				retried = true
				_, _ = fw.Write(protocol.BuildFrame(protocol.PTypeFileRetry, nil))
				f = readFrame(t, fw, dec, buf)
				if f.Type != protocol.PTypeFileData || binary.BigEndian.Uint32(f.Payload[0:4]) != seq {
					errCh <- errors.New("expected retry data frame")
					return
				}
			}
			chunk := f.Payload[4:]
			if len(chunk) > pktSize {
				errCh <- errors.New("chunk exceeds pktSize")
				return
			}
			received.Write(chunk)
		}
		_, _ = fw.Write(protocol.BuildFrame(protocol.PTypeFileEnd, nil))
		if !bytes.Equal(received.Bytes(), payload) {
			errCh <- errors.New("uploaded bytes mismatch")
			return
		}
		errCh <- nil
	}()

	var progressCalls int
	var lastSent int
	gotMD5, err := SendFramed(host, payload, func(sent, total int) {
		progressCalls++
		lastSent = sent
	})
	if err != nil {
		t.Fatalf("SendFramed: %v", err)
	}
	if gotMD5 != wantMD5 {
		t.Fatalf("md5 mismatch: got %s want %s", gotMD5, wantMD5)
	}
	if progressCalls == 0 || lastSent != len(payload) {
		t.Fatalf("unexpected progress: calls=%d lastSent=%d total=%d", progressCalls, lastSent, len(payload))
	}
	if err := <-errCh; err != nil {
		t.Fatalf("firmware goroutine: %v", err)
	}
}

func TestSendFramedCancelAndUnexpectedResponse(t *testing.T) {
	// Firmware cancels immediately after MD5.
	host, fw := newPipePair(t)
	go func() {
		dec := protocol.NewFrameDecoder()
		buf := make([]byte, 1024)
		_ = readFrame(t, fw, dec, buf)
		_, _ = fw.Write(protocol.BuildFrame(protocol.PTypeFileCan, nil))
	}()
	if _, err := SendFramed(host, []byte("M30\n"), nil); !errors.Is(err, ErrCanceled) {
		t.Fatalf("expected ErrCanceled, got %v", err)
	}

	// Firmware sends unexpected frame type during data loop -> host cancels with 0xB5.
	host2, fw2 := newPipePair(t)
	sawCan := make(chan bool, 1)
	go func() {
		dec := protocol.NewFrameDecoder()
		buf := make([]byte, 2048)
		_ = readFrame(t, fw2, dec, buf) // MD5
		_, _ = fw2.Write(protocol.BuildFrame(protocol.PTypeFileView, nil))
		_ = readFrame(t, fw2, dec, buf) // VIEW
		var seq [4]byte
		binary.BigEndian.PutUint32(seq[:], 1)
		_, _ = fw2.Write(protocol.BuildFrame(protocol.PTypeFileData, seq[:]))
		_ = readFrame(t, fw2, dec, buf) // DATA seq=1
		_, _ = fw2.Write(protocol.BuildFrame(protocol.PTypeFileMD5, []byte("bad")))
		f := readFrame(t, fw2, dec, buf)
		sawCan <- (f.Type == protocol.PTypeFileCan)
	}()
	if _, err := SendFramed(host2, []byte("M30\n"), nil); err == nil {
		t.Fatalf("expected error on unexpected frame")
	}
	if !<-sawCan {
		t.Fatalf("expected host to send PTYPE_FILE_CAN")
	}
}

func TestRecvFramedMultiPacketRetryAndMD5(t *testing.T) {
	host, fw := newPipePair(t)
	payload := bytes.Repeat([]byte("G0 X1 Y2\n"), 80) // 720 bytes -> 2 chunks
	sum := md5.Sum(payload)
	wantMD5 := hex.EncodeToString(sum[:])

	go func() {
		dec := protocol.NewFrameDecoder()
		buf := make([]byte, 4096)

		// 1. MD5 request
		f := readFrame(t, fw, dec, buf)
		if f.Type != protocol.PTypeFileMD5 {
			return
		}
		_, _ = fw.Write(protocol.BuildFrame(protocol.PTypeFileMD5, append([]byte(wantMD5), 0x00)))

		// 2. VIEW request (send an extra MD5 first to test skipping)
		f = readFrame(t, fw, dec, buf)
		if f.Type != protocol.PTypeFileView {
			return
		}
		_, _ = fw.Write(protocol.BuildFrame(protocol.PTypeFileMD5, []byte(wantMD5)))
		var view [6]byte
		binary.BigEndian.PutUint32(view[0:4], 2)
		binary.BigEndian.PutUint16(view[4:6], 512)
		_, _ = fw.Write(protocol.BuildFrame(protocol.PTypeFileView, view[:]))

		// 3. Seq 1 (send wrong seq once -> verify host retries with 0xB6)
		f = readFrame(t, fw, dec, buf)
		if f.Type != protocol.PTypeFileData {
			return
		}
		var wrong [8]byte
		binary.BigEndian.PutUint32(wrong[0:4], 99)
		_, _ = fw.Write(protocol.BuildFrame(protocol.PTypeFileData, wrong[:]))
		f = readFrame(t, fw, dec, buf)
		if f.Type != protocol.PTypeFileRetry {
			return
		}
		p1 := append([]byte{0, 0, 0, 1}, payload[:512]...)
		_, _ = fw.Write(protocol.BuildFrame(protocol.PTypeFileData, p1))

		// 4. Seq 2
		f = readFrame(t, fw, dec, buf)
		if f.Type != protocol.PTypeFileData {
			return
		}
		p2 := append([]byte{0, 0, 0, 2}, payload[512:]...)
		_, _ = fw.Write(protocol.BuildFrame(protocol.PTypeFileData, p2))

		// 5. END
		f = readFrame(t, fw, dec, buf)
		if f.Type == protocol.PTypeFileEnd {
			_, _ = fw.Write(protocol.BuildFrame(protocol.PTypeFileEnd, nil))
		}
	}()

	var out bytes.Buffer
	var lastRecv int
	n, gotMD5, err := RecvFramed(host, &out, func(r int) { lastRecv = r })
	if err != nil {
		t.Fatalf("RecvFramed: %v", err)
	}
	if n != len(payload) || lastRecv != len(payload) || gotMD5 != wantMD5 || !bytes.Equal(out.Bytes(), payload) {
		t.Fatalf("unexpected download result: n=%d last=%d md5=%s want=%s", n, lastRecv, gotMD5, wantMD5)
	}
}

func TestRecvFramedIfModifiedAndMD5MismatchAndCancel(t *testing.T) {
	// Not modified -> immediate abort with PTYPE_FILE_CAN.
	host, fw := newPipePair(t)
	md5Str := strings.Repeat("a", 32)
	sawCan := make(chan bool, 1)
	go func() {
		dec := protocol.NewFrameDecoder()
		buf := make([]byte, 1024)
		_ = readFrame(t, fw, dec, buf)
		_, _ = fw.Write(protocol.BuildFrame(protocol.PTypeFileMD5, []byte(md5Str)))
		f := readFrame(t, fw, dec, buf)
		sawCan <- (f.Type == protocol.PTypeFileCan)
	}()
	_, gotMD5, err := RecvFramedIfModified(host, io.Discard, md5Str, nil)
	if !errors.Is(err, ErrNotModified) || gotMD5 != md5Str {
		t.Fatalf("expected ErrNotModified with %s, got %s %v", md5Str, gotMD5, err)
	}
	if !<-sawCan {
		t.Fatalf("expected PTYPE_FILE_CAN on NotModified")
	}

	// Cancel during MD5 phase.
	host2, fw2 := newPipePair(t)
	go func() {
		dec := protocol.NewFrameDecoder()
		buf := make([]byte, 1024)
		_ = readFrame(t, fw2, dec, buf)
		_, _ = fw2.Write(protocol.BuildFrame(protocol.PTypeFileCan, nil))
	}()
	if _, _, err := RecvFramed(host2, io.Discard, nil); !errors.Is(err, ErrCanceled) {
		t.Fatalf("expected ErrCanceled, got %v", err)
	}

	// MD5 mismatch after full download.
	host3, fw3 := newPipePair(t)
	go func() {
		dec := protocol.NewFrameDecoder()
		buf := make([]byte, 1024)
		_ = readFrame(t, fw3, dec, buf) // MD5 req
		_, _ = fw3.Write(protocol.BuildFrame(protocol.PTypeFileMD5, []byte("00000000000000000000000000000000")))
		_ = readFrame(t, fw3, dec, buf) // VIEW req
		var view [6]byte
		binary.BigEndian.PutUint32(view[0:4], 1)
		binary.BigEndian.PutUint16(view[4:6], 512)
		_, _ = fw3.Write(protocol.BuildFrame(protocol.PTypeFileView, view[:]))
		_ = readFrame(t, fw3, dec, buf) // seq 1
		_, _ = fw3.Write(protocol.BuildFrame(protocol.PTypeFileData, []byte{0, 0, 0, 1, 'h', 'i'}))
		_ = readFrame(t, fw3, dec, buf) // END
		_, _ = fw3.Write(protocol.BuildFrame(protocol.PTypeFileEnd, nil))
	}()
	if _, _, err := RecvFramed(host3, io.Discard, nil); !errors.Is(err, ErrMD5Invalid) {
		t.Fatalf("expected ErrMD5Invalid, got %v", err)
	}
}
