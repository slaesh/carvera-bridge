//go:build !linux

package transport

import (
	"context"
	"fmt"
	"time"
)

type SerialTransport struct {
	device string
	baud   int
}

func NewSerialTransport(addr string) (*SerialTransport, error) {
	dev, baud, err := ParseSerialAddr(addr)
	if err != nil {
		return nil, err
	}
	return &SerialTransport{device: dev, baud: baud}, nil
}

func (t *SerialTransport) Address() string                 { return fmt.Sprintf("serial://%s?baud=%d", t.device, t.baud) }
func (t *SerialTransport) Baud() int                       { return t.baud }
func (t *SerialTransport) SupportsBaud(int) bool           { return false }
func (t *SerialTransport) SetBaud(int) error               { return fmt.Errorf("serial transport is only supported on linux") }
func (t *SerialTransport) Open(context.Context) error      { return fmt.Errorf("serial transport is only supported on linux") }
func (t *SerialTransport) Read([]byte) (int, error)        { return 0, fmt.Errorf("serial transport is only supported on linux") }
func (t *SerialTransport) Write([]byte) (int, error)       { return 0, fmt.Errorf("serial transport is only supported on linux") }
func (t *SerialTransport) SetReadDeadline(time.Time) error { return nil }
func (t *SerialTransport) Close() error                    { return nil }
