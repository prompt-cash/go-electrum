package electrum

import (
	"bufio"
	"context"
	"crypto/tls"
	"log"
	"net"
	"sync"
	"time"
)

// defaultWriteTimeout bounds how long sending one message may take before the connection is given up.
const defaultWriteTimeout = 30 * time.Second

// MaxMessageSize is the largest message in bytes accepted from a server; a larger one ends the
// connection with ErrMessageTooLarge. Set it before connecting.
var MaxMessageSize = 64 << 20

// TCPTransport store information about the TCP transport.
type TCPTransport struct {
	conn      net.Conn
	responses chan []byte
	errors    chan error

	closed    chan struct{}
	closeOnce sync.Once

	writeTimeout   time.Duration
	maxMessageSize int
}

// NewTCPTransport opens a new TCP connection to the remote server.
func NewTCPTransport(ctx context.Context, addr string) (*TCPTransport, error) {
	var d net.Dialer

	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}

	return newTransport(conn), nil
}

// NewSSLTransport opens a new SSL connection to the remote server.
func NewSSLTransport(ctx context.Context, addr string, config *tls.Config) (*TCPTransport, error) {
	dialer := tls.Dialer{
		NetDialer: &net.Dialer{},
		Config:    config,
	}
	conn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}

	return newTransport(conn), nil
}

func newTransport(conn net.Conn) *TCPTransport {
	t := &TCPTransport{
		conn:      conn,
		responses: make(chan []byte),
		errors:    make(chan error, 1), //Ekliptor> buffered: listen() sends at most 1 error, never block if the client stopped reading
		closed:    make(chan struct{}),

		writeTimeout:   defaultWriteTimeout,
		maxMessageSize: MaxMessageSize,
	}
	go t.listen()
	return t
}

func (t *TCPTransport) listen() {
	defer t.Close()
	reader := bufio.NewReader(t.conn)

	for {
		line, err := readLine(reader, t.maxMessageSize)
		if err != nil {
			t.errors <- err
			return
		}
		if DebugMode {
			log.Printf("%s [debug] %s -> %s", time.Now().Format("2006-01-02 15:04:05"), t.conn.RemoteAddr(), line)
		}

		select {
		case t.responses <- line:
		case <-t.closed:
			return
		}
	}
}

// readLine reads up to and including the next newline, but no more than about max bytes.
func readLine(reader *bufio.Reader, max int) ([]byte, error) {
	var line []byte
	for {
		part, err := reader.ReadSlice(nl)
		if len(line)+len(part) > max {
			return nil, ErrMessageTooLarge
		}
		line = append(line, part...)
		if err == nil {
			return line, nil
		}
		if err != bufio.ErrBufferFull {
			return nil, err
		}
	}
}

// SendMessage sends a message to the remote server through the TCP transport.
func (t *TCPTransport) SendMessage(body []byte) error {
	if DebugMode {
		log.Printf("%s [debug] %s <- %s", time.Now().Format("2006-01-02 15:04:05"), t.conn.RemoteAddr(), body)
	}

	if err := t.conn.SetWriteDeadline(time.Now().Add(t.writeTimeout)); err != nil {
		return err
	}
	_, err := t.conn.Write(body)
	return err
}

// Responses returns chan to TCP transport responses.
func (t *TCPTransport) Responses() <-chan []byte {
	return t.responses
}

// Errors returns chan to TCP transport errors.
func (t *TCPTransport) Errors() <-chan error {
	return t.errors
}

// Close closes the connection. It is safe to call more than once.
func (t *TCPTransport) Close() error {
	var err error
	t.closeOnce.Do(func() {
		close(t.closed)
		err = t.conn.Close()
	})
	return err
}
