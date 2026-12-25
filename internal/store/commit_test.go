package store

import (
	"bytes"
	"net"
	"net/url"
	"os"
	"sync/atomic"
	"testing"
)

// openLosingCommits connects with an account's rights through a proxy that passes on every COMMIT, but hangs up
// instead of returning the answer. The change is saved, and the program cannot know.
func openLosingCommits(t *testing.T, options string) *Store {
	t.Helper()
	address, err := url.Parse(os.Getenv("TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	target := address.Host
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return // the test is over
			}
			database, err := net.Dial("tcp", target)
			if err != nil {
				_ = client.Close()
				continue
			}
			var committing atomic.Bool
			pass := func(to, from net.Conn, stop func([]byte) bool) {
				defer func() { _, _ = to.Close(), from.Close() }()
				buffer := make([]byte, 4096)
				for {
					n, err := from.Read(buffer)
					if err != nil || stop(buffer[:n]) {
						return
					}
					if _, err := to.Write(buffer[:n]); err != nil {
						return
					}
				}
			}
			go pass(database, client, func(sent []byte) bool {
				if bytes.Contains(sent, []byte("commit")) {
					committing.Store(true)
				}
				return false
			})
			go pass(client, database, func([]byte) bool { return committing.Load() })
		}
	}()
	address.Host = listener.Addr().String()
	s, err := Open(t.Context(), address.String()+"&options="+options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

// Sending the visit again would count it twice.
func TestVisitIsNotRepeatedWhenCommitAnswerIsLost(t *testing.T) {
	db := openTestDB(t)
	site := db.addSite(t)
	if _, err := openLosingCommits(t, "-c%20role%3Dcounter_api").RecordVisit(t.Context(), site, named(site, "ann")); err == nil {
		t.Error("the visit was reported as saved, but its answer was lost")
	}
	db.wantCounts(t, site, 1, 1)
}
