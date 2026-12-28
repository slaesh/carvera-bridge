package mock

import (
	"crypto/md5"
	"encoding/hex"
	"fmt"
	"net"
	"path"
	"sort"
	"strings"
	"sync"

	"github.com/slaesh/carvera-bridge/internal/protocol"
)

// CarveraServer is an in-memory mock Carvera speaking Makera framed TCP + XMODEM.
type CarveraServer struct {
	ln    net.Listener
	mu    sync.Mutex
	files map[string][]byte
	state string
	ver   string
	wg    sync.WaitGroup
}

func StartCarveraServer(firmwareVersion string) (*CarveraServer, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	s := &CarveraServer{
		ln: ln,
		files: map[string][]byte{
			"/sd/config.txt":     []byte("# mock config\nmm_per_line_segment 5.0\n"),
			"/sd/config.default": []byte("# default config\n"),
			"/sd/FIRMWARE.CUR":   []byte("MOCKFW"),
		},
		state: "Idle",
		ver:   firmwareVersion,
	}
	s.wg.Add(1)
	go s.acceptLoop()
	return s, nil
}

func (s *CarveraServer) Addr() string { return s.ln.Addr().String() }

func (s *CarveraServer) Close() error {
	err := s.ln.Close()
	s.wg.Wait()
	return err
}

func (s *CarveraServer) SetFile(p string, data []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.files[p] = append([]byte(nil), data...)
}

func (s *CarveraServer) GetFile(p string) ([]byte, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, ok := s.files[p]
	if !ok {
		return nil, false
	}
	return append([]byte(nil), b...), true
}

func (s *CarveraServer) State() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state
}

func (s *CarveraServer) acceptLoop() {
	defer s.wg.Done()
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			return
		}
		s.wg.Add(1)
		go func(c net.Conn) {
			defer s.wg.Done()
			defer c.Close()
			s.handleConn(c)
		}(conn)
	}
}

func (s *CarveraServer) handleConn(c net.Conn) {
	dec := protocol.NewFrameDecoder()
	buf := make([]byte, 8192)
	var uploadPath string
	var uploadBuf []byte

	for {
		n, err := c.Read(buf)
		if err != nil {
			return
		}
		for _, f := range dec.Feed(buf[:n]) {
			switch f.Type {
			case protocol.PTypeCtrlSingle:
				if len(f.Payload) == 0 {
					continue
				}
				switch f.Payload[0] {
				case '?':
					s.mu.Lock()
					st := s.state
					s.mu.Unlock()
					line := fmt.Sprintf("<%s|MPos:10.000,20.000,5.000,0.000|WPos:0.000,0.000,5.000,0.000|R:0.0|G:0|F:0.0,400.0,100|S:0.0,12000.0,100.0,1,28.5|T:5,-12.00,-1,3.175|W:4.05|L:0,0,0,0.0,1.0|A:0|O:0.0|H:0>\n", st)
					_, _ = c.Write(protocol.BuildFrame(protocol.PTypeNormalInfo, []byte(line)))
				case '!':
					s.mu.Lock()
					s.state = "Hold"
					s.mu.Unlock()
				case '~':
					s.mu.Lock()
					s.state = "Run"
					s.mu.Unlock()
				case 0x18:
					s.mu.Lock()
					s.state = "Idle"
					s.mu.Unlock()
					_, _ = c.Write(protocol.BuildFrame(protocol.PTypeNormalInfo, []byte("ok\n")))
				}

			case protocol.PTypeCtrlMulti:
				cmd := strings.TrimSpace(string(f.Payload))
				s.handleTextCmd(c, cmd)

			case protocol.PTypeFileStart:
				cmd := strings.TrimSpace(string(f.Payload))
				if strings.HasPrefix(cmd, "upload ") {
					uploadPath = unescapePath(strings.TrimPrefix(cmd, "upload "))
					uploadBuf = uploadBuf[:0]
				} else if strings.HasPrefix(cmd, "download ") {
					p := unescapePath(strings.TrimPrefix(cmd, "download "))
					s.mu.Lock()
					data, ok := s.files[p]
					s.mu.Unlock()
					if !ok {
						_, _ = c.Write(protocol.BuildFrame(protocol.PTypeFileCan, nil))
						continue
					}
					sum := md5.Sum(data)
					_, _ = c.Write(protocol.BuildFrame(protocol.PTypeFileMD5, []byte(hex.EncodeToString(sum[:]))))
					for i := 0; i < len(data); i += 8192 {
						end := i + 8192
						if end > len(data) {
							end = len(data)
						}
						_, _ = c.Write(protocol.BuildFrame(protocol.PTypeFileData, data[i:end]))
					}
					_, _ = c.Write(protocol.BuildFrame(protocol.PTypeFileEnd, []byte{0x04}))
				}

			case protocol.PTypeFileMD5:
				_, _ = c.Write(protocol.BuildFrame(protocol.PTypeFileData, []byte{0x06}))

			case protocol.PTypeFileData:
				if uploadPath != "" && len(f.Payload) > 1 {
					uploadBuf = append(uploadBuf, f.Payload[1:]...)
					_, _ = c.Write(protocol.BuildFrame(protocol.PTypeFileData, []byte{0x06}))
				}

			case protocol.PTypeFileEnd:
				if uploadPath != "" {
					s.SetFile(uploadPath, uploadBuf)
					uploadPath = ""
					uploadBuf = nil
				}
				_, _ = c.Write(protocol.BuildFrame(protocol.PTypeFileEnd, []byte{0x06}))
			}
		}
	}
}

func (s *CarveraServer) handleTextCmd(c net.Conn, cmd string) {
	switch {
	case cmd == "version":
		_, _ = c.Write(protocol.BuildFrame(protocol.PTypeNormalInfo, []byte("version = "+s.ver+"\n")))
	case strings.HasPrefix(cmd, "ls -e -s "):
		dir := unescapePath(strings.TrimPrefix(cmd, "ls -e -s "))
		if !strings.HasSuffix(dir, "/") {
			dir += "/"
		}
		s.mu.Lock()
		var lines []string
		keys := make([]string, 0, len(s.files))
		for k := range s.files {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		seenDirs := map[string]bool{}
		for _, k := range keys {
			if !strings.HasPrefix(k, dir) {
				continue
			}
			rest := strings.TrimPrefix(k, dir)
			if idx := strings.IndexByte(rest, '/'); idx >= 0 {
				d := rest[:idx] + "/"
				if !seenDirs[d] {
					seenDirs[d] = true
					lines = append(lines, fmt.Sprintf("%s 0 20261228120000\r\n", d))
				}
			} else {
				lines = append(lines, fmt.Sprintf("%s %d 20261228120000\r\n", path.Base(k), len(s.files[k])))
			}
		}
		s.mu.Unlock()
		if len(lines) > 0 {
			_, _ = c.Write(protocol.BuildFrame(protocol.PTypeLoadInfo, []byte(strings.Join(lines, ""))))
		}
		_, _ = c.Write(protocol.BuildFrame(protocol.PTypeLoadFinish, nil))
	case strings.HasPrefix(cmd, "md5sum "):
		p := unescapePath(strings.TrimSuffix(strings.TrimPrefix(cmd, "md5sum "), " -e"))
		s.mu.Lock()
		data, ok := s.files[p]
		s.mu.Unlock()
		if ok {
			sum := md5.Sum(data)
			_, _ = c.Write(protocol.BuildFrame(protocol.PTypeLoadInfo, []byte(hex.EncodeToString(sum[:])+"\r\n")))
		}
		_, _ = c.Write(protocol.BuildFrame(protocol.PTypeLoadFinish, nil))
	case strings.HasPrefix(cmd, "rm "):
		p := unescapePath(strings.TrimSuffix(strings.TrimPrefix(cmd, "rm "), " -e"))
		s.mu.Lock()
		delete(s.files, p)
		s.mu.Unlock()
		_, _ = c.Write(protocol.BuildFrame(protocol.PTypeNormalInfo, []byte("ok\n")))
	case strings.HasPrefix(cmd, "play "):
		s.mu.Lock()
		s.state = "Run"
		s.mu.Unlock()
		_, _ = c.Write(protocol.BuildFrame(protocol.PTypeNormalInfo, []byte("ok\n")))
	case cmd == "suspend":
		s.mu.Lock()
		s.state = "Hold"
		s.mu.Unlock()
		_, _ = c.Write(protocol.BuildFrame(protocol.PTypeNormalInfo, []byte("ok\n")))
	case cmd == "resume":
		s.mu.Lock()
		s.state = "Run"
		s.mu.Unlock()
		_, _ = c.Write(protocol.BuildFrame(protocol.PTypeNormalInfo, []byte("ok\n")))
	default:
		_, _ = c.Write(protocol.BuildFrame(protocol.PTypeNormalInfo, []byte("ok: "+cmd+"\n")))
	}
}

func unescapePath(s string) string {
	return strings.NewReplacer(
		"\x01", " ",
		"\x02", "?",
		"\x03", "&",
		"\x04", "!",
		"\x05", "~",
	).Replace(strings.TrimSpace(s))
}
