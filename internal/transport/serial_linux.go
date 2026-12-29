//go:build linux

package transport

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

// SerialTransport connects to a Carvera over a USB serial port (e.g. FTDI FT232R)
// using pure-Go Linux syscalls (zero CGO).
type SerialTransport struct {
	device      string
	initialBaud int
	baud        int

	mu       sync.Mutex
	writeMu  sync.Mutex
	fd       int
	deadline time.Time
}

// NewSerialTransport creates a SerialTransport for the given device path and baud rate.
func NewSerialTransport(addr string) (*SerialTransport, error) {
	dev, baud, err := ParseSerialAddr(addr)
	if err != nil {
		return nil, err
	}
	return &SerialTransport{device: dev, initialBaud: baud, baud: baud, fd: -1}, nil
}

func (t *SerialTransport) Address() string {
	t.mu.Lock()
	baud := t.baud
	t.mu.Unlock()
	return fmt.Sprintf("serial://%s?baud=%d", t.device, baud)
}

func (t *SerialTransport) Baud() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.baud
}

func (t *SerialTransport) SupportsBaud(baud int) bool {
	_, err := baudRateConstant(baud)
	return err == nil
}

func (t *SerialTransport) SetBaud(baud int) error {
	speed, err := baudRateConstant(baud)
	if err != nil {
		return err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.fd < 0 {
		return os.ErrClosed
	}
	if err := configureRawTermios(t.fd, speed); err != nil {
		return fmt.Errorf("serial set baud %d on %s: %w", baud, t.device, err)
	}
	t.baud = baud
	return nil
}

func (t *SerialTransport) Open(_ context.Context) error {
	t.mu.Lock()
	defer t.mu.Unlock()

	if t.fd >= 0 {
		_ = syscall.Close(t.fd)
		t.fd = -1
	}

	speed, err := baudRateConstant(t.initialBaud)
	if err != nil {
		return err
	}

	fd, err := syscall.Open(t.device, syscall.O_RDWR|syscall.O_NOCTTY|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0666)
	if err != nil {
		return fmt.Errorf("serial open %s: %w", t.device, err)
	}

	if err := configureRawTermios(fd, speed); err != nil {
		_ = syscall.Close(fd)
		return fmt.Errorf("serial configure %s: %w", t.device, err)
	}

	t.baud = t.initialBaud
	t.fd = fd
	t.deadline = time.Time{}
	return nil
}

func (t *SerialTransport) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for {
		t.mu.Lock()
		fd := t.fd
		dl := t.deadline
		t.mu.Unlock()
		if fd < 0 {
			return 0, os.ErrClosed
		}

		n, err := syscall.Read(fd, p)
		if n > 0 {
			return n, nil
		}
		if err != nil && !errors.Is(err, syscall.EAGAIN) && !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			return 0, err
		}
		if errors.Is(err, syscall.EINTR) {
			continue
		}

		var tv *syscall.Timeval
		if !dl.IsZero() {
			rem := time.Until(dl)
			if rem <= 0 {
				return 0, os.ErrDeadlineExceeded
			}
			tmp := syscall.NsecToTimeval(rem.Nanoseconds())
			tv = &tmp
		}

		var rfds syscall.FdSet
		if err := fdSetSet(&rfds, fd); err != nil {
			return 0, err
		}
		ready, serr := syscall.Select(fd+1, &rfds, nil, nil, tv)
		if errors.Is(serr, syscall.EINTR) {
			continue
		}
		if serr != nil {
			return 0, serr
		}
		if ready == 0 {
			return 0, os.ErrDeadlineExceeded
		}
	}
}

func (t *SerialTransport) Write(p []byte) (int, error) {
	// Serialize writes so emergency abort (0x18) never interleaves mid-frame.
	t.writeMu.Lock()
	defer t.writeMu.Unlock()

	t.mu.Lock()
	fd := t.fd
	t.mu.Unlock()
	if fd < 0 {
		return 0, os.ErrClosed
	}

	total := 0
	for total < len(p) {
		n, err := syscall.Write(fd, p[total:])
		if n > 0 {
			total += n
		}
		if err != nil {
			if errors.Is(err, syscall.EINTR) {
				continue
			}
			if errors.Is(err, syscall.EAGAIN) || errors.Is(err, syscall.EWOULDBLOCK) {
				var wfds syscall.FdSet
				if serr := fdSetSet(&wfds, fd); serr != nil {
					return total, serr
				}
				tmp := syscall.NsecToTimeval((2 * time.Second).Nanoseconds())
				ready, serr := syscall.Select(fd+1, nil, &wfds, nil, &tmp)
				if serr != nil && !errors.Is(serr, syscall.EINTR) {
					return total, serr
				}
				if ready == 0 {
					return total, os.ErrDeadlineExceeded
				}
				continue
			}
			return total, err
		}
	}
	return total, nil
}

func (t *SerialTransport) SetReadDeadline(deadline time.Time) error {
	t.mu.Lock()
	t.deadline = deadline
	t.mu.Unlock()
	return nil
}

func (t *SerialTransport) Close() error {
	t.mu.Lock()
	fd := t.fd
	t.fd = -1
	t.mu.Unlock()
	if fd >= 0 {
		return syscall.Close(fd)
	}
	return nil
}

func fdSetSet(s *syscall.FdSet, fd int) error {
	const bits = 64
	if fd < 0 || fd >= len(s.Bits)*bits {
		return fmt.Errorf("serial file descriptor %d out of range for select(2)", fd)
	}
	s.Bits[fd/bits] |= 1 << (uint(fd) % bits)
	return nil
}

func configureRawTermios(fd int, speed uint32) error {
	var t syscall.Termios
	if _, _, errno := syscall.Syscall6(syscall.SYS_IOCTL, uintptr(fd), syscall.TCGETS, uintptr(unsafe.Pointer(&t)), 0, 0, 0); errno != 0 {
		return errno
	}

	const (
		cbaud   = 0x100f
		cbaudex = 0x1000
		crtscts = 0x80000000
	)
	// Raw 8N1 mode, no echo, no canonical processing, no software/hardware flow control.
	t.Iflag &^= syscall.IGNBRK | syscall.BRKINT | syscall.PARMRK | syscall.ISTRIP | syscall.INLCR | syscall.IGNCR | syscall.ICRNL | syscall.IXON | syscall.IXOFF | syscall.IXANY
	t.Oflag &^= syscall.OPOST
	t.Lflag &^= syscall.ECHO | syscall.ECHONL | syscall.ICANON | syscall.ISIG | syscall.IEXTEN
	t.Cflag &^= syscall.CSIZE | syscall.PARENB | syscall.CSTOPB | cbaud | cbaudex | crtscts
	t.Cflag |= syscall.CS8 | syscall.CREAD | syscall.CLOCAL | speed

	t.Ispeed = speed
	t.Ospeed = speed
	t.Cc[syscall.VMIN] = 0
	t.Cc[syscall.VTIME] = 0

	if _, _, errno := syscall.Syscall6(syscall.SYS_IOCTL, uintptr(fd), syscall.TCSETS, uintptr(unsafe.Pointer(&t)), 0, 0, 0); errno != 0 {
		return errno
	}
	return nil
}

func baudRateConstant(baud int) (uint32, error) {
	switch baud {
	case 9600:
		return syscall.B9600, nil
	case 19200:
		return syscall.B19200, nil
	case 38400:
		return syscall.B38400, nil
	case 57600:
		return syscall.B57600, nil
	case 115200:
		return syscall.B115200, nil
	case 230400:
		return syscall.B230400, nil
	case 460800:
		return syscall.B460800, nil
	case 921600:
		return syscall.B921600, nil
	case 1000000:
		return syscall.B1000000, nil
	case 1152000:
		return syscall.B1152000, nil
	case 1500000:
		return syscall.B1500000, nil
	case 2000000:
		return syscall.B2000000, nil
	case 2500000:
		return syscall.B2500000, nil
	case 3000000:
		return syscall.B3000000, nil
	default:
		return 0, fmt.Errorf("unsupported serial baud rate: %d", baud)
	}
}
