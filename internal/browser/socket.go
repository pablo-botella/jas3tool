package browser

import (
	"bufio"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sync"
	"time"
)

// socket is the client side of a WebSocket, with what the developer tools need of it.
type socket struct {
	conn net.Conn
	in   *bufio.Reader
	mu   sync.Mutex // of what is written
}

func dial(address string) (*socket, error) {
	u, err := url.Parse(address)
	if err != nil {
		return nil, err
	}
	conn, err := net.DialTimeout("tcp", u.Host, 10*time.Second)
	if err != nil {
		return nil, err
	}
	key := make([]byte, 16)
	rand.Read(key)
	fmt.Fprintf(conn, "GET %s HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: %s\r\n\r\n",
		u.RequestURI(), u.Host, base64.StdEncoding.EncodeToString(key))
	in := bufio.NewReader(conn)
	res, err := http.ReadResponse(in, nil)
	if err == nil && res.StatusCode != http.StatusSwitchingProtocols {
		err = fmt.Errorf("%s: %s", address, res.Status)
	}
	if err != nil {
		conn.Close()
		return nil, err
	}
	return &socket{conn: conn, in: in}, nil
}

const (
	frameText  = 1
	frameClose = 8
	framePing  = 9
	framePong  = 10
)

func (s *socket) frame(kind byte, data []byte) error {
	head := []byte{0x80 | kind}
	switch n := len(data); {
	case n < 126:
		head = append(head, 0x80|byte(n))
	case n < 1<<16:
		head = binary.BigEndian.AppendUint16(append(head, 0x80|126), uint16(n))
	default:
		head = binary.BigEndian.AppendUint64(append(head, 0x80|127), uint64(n))
	}
	// What a client says goes with a mask. It does not have to be a good one here.
	mask := [4]byte{0x3c, 0x5a, 0xa5, 0xc3}
	out := append(head, mask[:]...)
	for i, b := range data {
		out = append(out, b^mask[i%4])
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.conn.Write(out)
	return err
}

func (s *socket) write(data []byte) error { return s.frame(frameText, data) }

// read gives the next message whole, however many frames it comes in.
func (s *socket) read() ([]byte, error) {
	var out []byte
	for {
		var head [2]byte
		if _, err := io.ReadFull(s.in, head[:]); err != nil {
			return nil, err
		}
		n := uint64(head[1] & 0x7f)
		switch n {
		case 126:
			var b [2]byte
			if _, err := io.ReadFull(s.in, b[:]); err != nil {
				return nil, err
			}
			n = uint64(binary.BigEndian.Uint16(b[:]))
		case 127:
			var b [8]byte
			if _, err := io.ReadFull(s.in, b[:]); err != nil {
				return nil, err
			}
			n = binary.BigEndian.Uint64(b[:])
		}
		if n > 1<<30 {
			return nil, fmt.Errorf("a frame of %d bytes", n)
		}
		data := make([]byte, n)
		if _, err := io.ReadFull(s.in, data); err != nil {
			return nil, err
		}
		switch head[0] & 0x0f {
		case frameClose:
			return nil, io.EOF
		case framePing:
			if err := s.frame(framePong, data); err != nil {
				return nil, err
			}
		case framePong:
		default:
			out = append(out, data...)
			if head[0]&0x80 != 0 {
				return out, nil
			}
		}
	}
}

func (s *socket) close() {
	s.frame(frameClose, nil)
	s.conn.Close()
}
