package store

import (
	"context"
	"net"
	"net/url"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// visitTimeout is the time the API gives a whole visit.
const visitTimeout = 5 * time.Second

// proxy stands between the store and the real database, and can fail the way a network does: silently.
type proxy struct {
	target  string
	swallow atomic.Bool   // new connections are accepted, but never answered
	delay   time.Duration // added to everything sent in either direction

	mu    sync.Mutex
	dead  *atomic.Bool // shared by the connections opened since the last cut
	conns []net.Conn
}

// openThroughProxy connects as the API's account, with the proxy in between.
func openThroughProxy(t *testing.T) (*proxy, *Store) {
	t.Helper()
	return openThroughSlowProxy(t, 0, "-c%20role%3Dcounter_api")
}

// openThroughSlowProxy takes the delay of every message, and options that choose the account.
func openThroughSlowProxy(t *testing.T, delay time.Duration, options string) (*proxy, *Store) {
	t.Helper()
	address, err := url.Parse(os.Getenv("TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &proxy{target: address.Host, dead: new(atomic.Bool), delay: delay}
	go p.serve(listener)

	address.Host = listener.Addr().String()
	s, err := Open(t.Context(), address.String()+"&options="+options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = listener.Close()
		p.mu.Lock()
		for _, conn := range p.conns {
			_ = conn.Close()
		}
		p.mu.Unlock()
		s.Close()
	})
	return p, s
}

func (p *proxy) serve(listener net.Listener) {
	for {
		client, err := listener.Accept()
		if err != nil {
			return // the test is over
		}
		p.mu.Lock()
		p.conns = append(p.conns, client)
		dead := p.dead
		p.mu.Unlock()
		if p.swallow.Load() {
			continue
		}
		database, err := net.Dial("tcp", p.target)
		if err != nil {
			_ = client.Close()
			continue
		}
		p.mu.Lock()
		p.conns = append(p.conns, database)
		p.mu.Unlock()
		go forward(database, client, dead, p.delay)
		go forward(client, database, dead, p.delay)
	}
}

// forward passes bytes on until the connection dies. After that it drops them and tells nobody.
func forward(to, from net.Conn, dead *atomic.Bool, delay time.Duration) {
	buffer := make([]byte, 4096)
	for {
		n, err := from.Read(buffer)
		if dead.Load() {
			if err != nil {
				return
			}
			continue
		}
		if err != nil {
			_ = to.Close()
			return
		}
		time.Sleep(delay)
		_, _ = to.Write(buffer[:n]) // a failed write also ends the next read
	}
}

// cut kills every open connection without closing it. New connections work.
func (p *proxy) cut() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.dead.Store(true)
	p.dead = new(atomic.Bool)
}

func TestVisitsWorkSoonAfterConnectionsHung(t *testing.T) {
	t.Parallel()
	db := openTestDB(t)
	site := db.addSite(t)
	p, s := openThroughProxy(t)

	// Four visits give up, and leave the whole pool busy with connecting.
	p.swallow.Store(true)
	var wg sync.WaitGroup
	for range maxConns {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
			defer cancel()
			if _, err := s.RecordVisit(ctx, site, named(site, "ann")); err == nil {
				t.Error("a visit succeeded without a connection")
			}
		})
	}
	wg.Wait()
	p.swallow.Store(false)

	ctx, cancel := context.WithTimeout(t.Context(), visitTimeout)
	defer cancel()
	if _, err := s.RecordVisit(ctx, site, named(site, "ann")); err != nil {
		t.Fatalf("first visit after the fault: %v", err)
	}
	db.wantCounts(t, site, 1, 1)
}

// fillPool leaves the pool with as many open, unused connections as it can have.
func (s *Store) fillPool(t *testing.T) {
	t.Helper()
	for range maxConns {
		conn, err := s.pool.Acquire(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		// Closing the store waits for every connection, so a failed test must give its own back too.
		defer conn.Release()
	}
}

func TestVisitReplacesSilentlyDeadConnections(t *testing.T) {
	t.Parallel()
	db := openTestDB(t)
	site := db.addSite(t)
	p, s := openThroughProxy(t)

	s.fillPool(t) // so the next visit can meet only dead connections
	p.cut()

	for visit := range 2 {
		began := time.Now()
		ctx, cancel := context.WithTimeout(t.Context(), visitTimeout)
		_, err := s.RecordVisit(ctx, site, named(site, "ann"))
		cancel()
		if err != nil {
			t.Fatalf("visit %d after the connections died: %v", visit+1, err)
		}
		t.Logf("visit %d took %v", visit+1, time.Since(began))
	}
	db.wantCounts(t, site, 2, 1)
}

// Every check of a connection fails here, so only a new connection that is used without one can answer.
func TestReadsWorkWhenEachTripIsSlow(t *testing.T) {
	t.Parallel()
	db := openTestDB(t)
	site := db.addSite(t)
	_, s := openThroughSlowProxy(t, pingTimeout*6/10, "-c%20role%3Dcounter_api") // so there and back takes longer than a check may
	for read := range 2 {
		ctx, cancel := context.WithTimeout(t.Context(), visitTimeout)
		_, err := s.SiteTotals(ctx, site.ID)
		cancel()
		if err != nil {
			t.Errorf("read %d: %v", read+1, err)
		}
	}
}

// A caller who leaves while connecting leaves a new connection behind, which can die before anyone uses it.
func TestUnusedNewConnectionIsCheckedLater(t *testing.T) {
	t.Parallel()
	db := openTestDB(t)
	site := db.addSite(t)
	p, s := openThroughSlowProxy(t, 20*time.Millisecond, "-c%20role%3Dcounter_api")
	ctx, leave := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer leave()
	if err := s.Ping(ctx); err == nil {
		t.Fatal("the caller did not leave while connecting")
	}
	for end := time.Now().Add(visitTimeout); s.pool.Stat().IdleConns() == 0; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the connection was never opened")
		}
	}
	for _, conn := range s.pool.AcquireAllIdle(t.Context()) {
		data := conn.Conn().PgConn().CustomData()
		opened, isNew := data[openedAt].(time.Time)
		if !isNew {
			t.Error("the connection was used already")
		}
		data[openedAt] = opened.Add(-justOpened) // as if this much time had passed
		conn.Release()
	}
	p.cut()
	ctx, cancel := context.WithTimeout(t.Context(), visitTimeout)
	defer cancel()
	if _, err := s.SiteTotals(ctx, site.ID); err != nil {
		t.Errorf("first read: %v", err)
	}
}

// A database that restarts or goes to sleep ends its connections, and the next requests can arrive at once.
func TestFirstRequestsWorkAfterDatabaseEndedConnections(t *testing.T) {
	db := openTestDB(t)
	site := db.addSite(t)
	var name string
	db.api, name = openNamed(t)
	requests := map[string]func() error{
		"health check": func() error { return db.api.Ping(t.Context()) },
		"site list":    func() error { _, err := db.api.VerifiedSites(t.Context()); return err },
		"totals":       func() error { _, err := db.api.SiteTotals(t.Context(), site.ID); return err },
		"visit":        func() error { _, err := db.api.RecordVisit(t.Context(), site, named(site, "ann")); return err },
	}
	const together = 2 * maxConns
	for kind, request := range requests {
		db.api.fillPool(t)
		// Waits until each connection has ended, and fails if one does not.
		if ended := db.owner.count(t, `
			SELECT count(*) FILTER (WHERE pg_terminate_backend(pid, 5000)) FROM pg_stat_activity WHERE application_name = $1`, name); ended != maxConns {
			t.Fatalf("%d connections ended, want %d", ended, maxConns)
		}
		var wg sync.WaitGroup
		for range together {
			wg.Go(func() {
				if err := request(); err != nil {
					t.Errorf("%s: %v", kind, err)
				}
			})
		}
		wg.Wait()
	}
	db.wantCounts(t, site, together, 1)
}
