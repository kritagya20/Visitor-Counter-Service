package main

import (
	"bytes"
	"io"
	"net"
	"testing"
	"time"
)

const delay = 50 * time.Millisecond

// dialEcho returns a delayed connection to a server that sends everything back.
func dialEcho(t *testing.T) net.Conn {
	t.Helper()
	listen := func() net.Listener {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { listener.Close() })
		return listener
	}
	echo, proxy := listen(), listen()
	go func() {
		for {
			conn, err := echo.Accept()
			if err != nil {
				return
			}
			go func() {
				_, _ = io.Copy(conn, conn)
				_ = conn.Close()
			}()
		}
	}()
	go func() { _ = serve(proxy, echo.Addr().String(), delay) }()

	conn, err := net.Dial("tcp", proxy.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	return conn
}

func TestEachTripIsDelayed(t *testing.T) {
	conn := dialEcho(t)
	start := time.Now()
	for range 3 {
		if _, err := conn.Write([]byte("ping")); err != nil {
			t.Fatal(err)
		}
		if _, err := io.ReadFull(conn, make([]byte, 4)); err != nil {
			t.Fatal(err)
		}
	}
	if took := time.Since(start); took < 3*delay {
		t.Errorf("3 trips took %v, want at least %v", took, 3*delay)
	}
}

// 200 KB arrive in at least 50 pieces. If each waited its turn, this would take 2.5 seconds.
func TestLargeMessageWaitsOnce(t *testing.T) {
	conn := dialEcho(t)
	want := bytes.Repeat([]byte("0123456789"), 20_000)
	start := time.Now()
	go func() { _, _ = conn.Write(want) }()
	got := make([]byte, len(want))
	if _, err := io.ReadFull(conn, got); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > 20*delay {
		t.Errorf("one large message took %v, want about %v", took, delay)
	}
	if !bytes.Equal(got, want) {
		t.Error("the message changed on the way")
	}
}

func TestClosingEndsBothSides(t *testing.T) {
	conn := dialEcho(t)
	if err := conn.(*net.TCPConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Read(make([]byte, 1)); err != io.EOF {
		t.Errorf("read after closing = %v, want EOF", err)
	}
}
