// Command delay passes connections on to a database and makes every trip there a little longer. It imitates a
// database that is not on the same computer.
package main

import (
	"flag"
	"io"
	"log"
	"net"
	"time"
)

func main() {
	listen := flag.String("listen", "", "address to listen on")
	to := flag.String("to", "", "address of the database")
	delay := flag.Duration("delay", 5*time.Millisecond, "time added to each trip")
	flag.Parse()

	listener, err := net.Listen("tcp", *listen)
	if err != nil {
		log.Fatal(err)
	}
	log.Fatal(serve(listener, *to, *delay))
}

// serve passes on every connection until the listener is closed.
func serve(listener net.Listener, to string, delay time.Duration) error {
	for {
		client, err := listener.Accept()
		if err != nil {
			return err
		}
		database, err := net.Dial("tcp", to)
		if err != nil {
			_ = client.Close()
			continue
		}
		go forwardLater(database, client, delay)
		go func() {
			_, _ = io.Copy(client, database)
			_ = client.Close()
		}()
	}
}

// piece is some data and the time at which it may go on.
type piece struct {
	data []byte
	at   time.Time
}

// forwardLater passes data on after the delay. Reading does not wait for writing, so pieces that arrive together
// wait together, like on a real network.
func forwardLater(to, from net.Conn, delay time.Duration) {
	defer to.Close()
	pieces := make(chan piece, 1024)
	go func() {
		defer close(pieces)
		for {
			buffer := make([]byte, 4096)
			n, err := from.Read(buffer)
			if n > 0 {
				pieces <- piece{buffer[:n], time.Now().Add(delay)}
			}
			if err != nil {
				return
			}
		}
	}()
	for p := range pieces {
		time.Sleep(time.Until(p.at))
		_, _ = to.Write(p.data) // a failed write means that the connection is closing anyway
	}
}
