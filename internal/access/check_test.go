package access

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"errors"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const testCode = "5f0c6a4be2d1937780a1b2c3d4e5f60718293a4b5c6d7e8f9012a3b4c5d6e7f8"

// testSite is a real TLS server on this computer that a checker reaches under the name example.com.
type testSite struct {
	requests atomic.Int64
}

// startSite answers for example.com with a certificate for certName. The checker trusts it only if trusted.
// Everything else about the checker is real, including its dialer.
func startSite(t *testing.T, certName string, trusted bool, handler http.HandlerFunc) (*testSite, *Checker) {
	t.Helper()
	site := &testSite{}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		site.requests.Add(1)
		handler(w, r)
	}))
	certificate, root := newCertificate(t, certName)
	server.TLS = &tls.Config{Certificates: []tls.Certificate{certificate}}
	server.Config.ErrorLog = log.New(io.Discard, "", 0) // refused certificates are expected
	server.StartTLS()
	t.Cleanup(server.Close)

	c := newChecker(func(netip.AddrPort) error { return nil })
	connectTo(c, server.Listener.Addr().String())
	if trusted {
		roots := x509.NewCertPool()
		roots.AddCert(root)
		c.client.Transport.(*http.Transport).TLSClientConfig = &tls.Config{RootCAs: roots}
	}
	return site, c
}

// connectTo stands between a name and the checker's own dialer, which still sees the address.
func connectTo(c *Checker, address string) {
	transport := c.client.Transport.(*http.Transport)
	dial := transport.DialContext
	transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return dial(ctx, network, address)
	}
}

func newCertificate(t *testing.T, name string) (tls.Certificate, *x509.Certificate) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: name}, DNSNames: []string{name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	root, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, root
}

func TestCheckFile(t *testing.T) {
	send := func(status int, body string, headers ...string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			for i := 0; i < len(headers); i += 2 {
				w.Header().Set(headers[i], headers[i+1])
			}
			w.WriteHeader(status)
			_, _ = io.WriteString(w, body)
		}
	}
	var zipped bytes.Buffer
	zip := gzip.NewWriter(&zipped)
	_, _ = zip.Write([]byte(testCode))
	_ = zip.Close()

	for name, tt := range map[string]struct {
		handler http.HandlerFunc
		want    string // part of the error; empty when the code is found
	}{
		"right code":        {send(200, testCode), ""},
		"new line":          {send(200, "\r\n"+testCode+"\n"), ""},
		"largest file":      {send(200, testCode+strings.Repeat(" ", 1024-len(testCode))), ""},
		"too large":         {send(200, testCode+strings.Repeat(" ", 1025-len(testCode))), "larger than 1024 bytes"},
		"wrong code":        {send(200, strings.Repeat("0", 64)), ErrNoCode.Error()},
		"code inside text":  {send(200, "code: "+testCode), ErrNoCode.Error()},
		"empty":             {send(200, ""), ErrNoCode.Error()},
		"missing":           {send(404, testCode), "status 404"},
		"server error":      {send(500, testCode), "status 500"},
		"other success":     {send(203, testCode), "status 203"},
		"compressed":        {send(200, zipped.String(), "Content-Encoding", "gzip"), ErrNoCode.Error()},
		"to the same site":  {send(301, testCode, "Location", "/other.txt"), "status 301"},
		"to another site":   {send(302, testCode, "Location", "https://www.example.com/visitor-counter-verification.txt"), "status 302"},
		"to plain HTTP":     {send(307, testCode, "Location", "http://example.com/visitor-counter-verification.txt"), "status 307"},
		"without a target":  {send(302, testCode), "status 302"},
		"too large headers": {send(200, testCode, "X-Long", strings.Repeat("a", 64<<10)), "cannot read"},
		"hostile text":      {send(200, "\x1b[2Jowned"), ErrNoCode.Error()},
	} {
		t.Run(name, func(t *testing.T) {
			site, c := startSite(t, "example.com", true, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" || r.Host != "example.com" || r.URL.String() != "/visitor-counter-verification.txt" {
					t.Errorf("request = %s %s%s", r.Method, r.Host, r.URL)
				}
				tt.handler(w, r)
			})
			err := c.Check(t.Context(), MethodFile, "example.com", Hash(testCode))
			switch {
			case tt.want == "" && err != nil:
				t.Errorf("error = %v, want the code to be found", err)
			case tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)):
				t.Errorf("error = %v, want one about %q", err, tt.want)
			case err != nil && strings.ContainsAny(err.Error(), "\x1b\n"):
				t.Errorf("error = %q, want no text from the site", err)
			}
			if n := site.requests.Load(); n != 1 {
				t.Errorf("%d requests, want 1", n)
			}
		})
	}
}

// Without this, anyone between the operator and the site could pretend to be the site.
func TestCheckRefusesWrongCertificates(t *testing.T) {
	for name, tt := range map[string]struct {
		certName string
		trusted  bool
	}{
		"unknown issuer": {"example.com", false},
		"another name":   {"another.example", true},
		"hostile name":   {"\x1b[2Jowned.example", true},
	} {
		t.Run(name, func(t *testing.T) {
			site, c := startSite(t, tt.certName, tt.trusted, func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, testCode)
			})
			err := c.Check(t.Context(), MethodFile, "example.com", Hash(testCode))
			if err == nil || !strings.Contains(err.Error(), "certificate") || strings.Contains(err.Error(), "\x1b") {
				t.Errorf("error = %q, want one about the certificate, without control characters", err)
			}
			if n := site.requests.Load(); n != 0 {
				t.Errorf("the site got %d requests, want none", n)
			}
		})
	}
}

// Nothing has to listen on this port: without the rule, the error would be a refused connection.
func TestCheckSeesTheRealAddress(t *testing.T) {
	for _, address := range []string{"127.0.0.1:443", "[::1]:443", "[::ffff:127.0.0.1]:443"} {
		c := NewChecker()
		connectTo(c, address)
		if err := c.Check(t.Context(), MethodFile, "example.com", Hash(testCode)); !errors.Is(err, ErrPrivateAddress) {
			t.Errorf("%s: %v, want %v", address, err, ErrPrivateAddress)
		}
	}
	c := NewChecker()
	if err := c.Check(t.Context(), MethodFile, "localhost", Hash(testCode)); !errors.Is(err, ErrPrivateAddress) {
		t.Errorf("a name of this computer: %v, want %v", err, ErrPrivateAddress)
	}
}

func TestCheckTarget(t *testing.T) {
	for _, address := range []string{"8.8.8.8", "::ffff:1.1.1.1", "2606:4700:4700::1111", "2a00:1450:4001:800::200e"} {
		if err := checkTarget(netip.AddrPortFrom(netip.MustParseAddr(address), 443)); err != nil {
			t.Errorf("%s: %v, want it allowed", address, err)
		}
		for _, port := range []uint16{80, 8443} {
			if err := checkTarget(netip.AddrPortFrom(netip.MustParseAddr(address), port)); !errors.Is(err, ErrPort) {
				t.Errorf("%s port %d: %v, want %v", address, port, err, ErrPort)
			}
		}
	}
	for _, address := range []string{
		"0.0.0.0", "0.1.2.3", "10.0.0.1", "10.255.255.255", "100.64.0.1", "100.127.255.255", "127.0.0.1", "127.9.9.9",
		"169.254.169.254", "172.16.0.1", "172.31.255.255", "192.0.0.8", "192.0.2.1", "192.88.99.1", "192.168.1.1",
		"198.18.0.1", "198.19.255.255", "198.51.100.1", "203.0.113.1", "224.0.0.1", "240.0.0.1", "255.255.255.255",
		"::", "::1", "::ffff:127.0.0.1", "::ffff:10.0.0.1", "::ffff:192.0.2.1", "::127.0.0.1", "64:ff9b::7f00:1", "64:ff9b:1::1", "100::1",
		"2001::1", "2001:1ff:ffff::1", "2001:db8::1", "2002:7f00:1::", "3fff::1", "4000::1", "5f00::1",
		"fc00::1", "fd12::1", "fe80::1", "fec0::1", "ff02::1",
	} {
		if err := checkTarget(netip.AddrPortFrom(netip.MustParseAddr(address), 443)); !errors.Is(err, ErrPrivateAddress) {
			t.Errorf("%s: %v, want %v", address, err, ErrPrivateAddress)
		}
	}
}

// A proxy would connect in the checker's place, to any address. Go reads the proxy variables only once, so a
// test that sets them would prove nothing.
func TestCheckerSettings(t *testing.T) {
	c := NewChecker()
	if c.client.Transport.(*http.Transport).Proxy != nil {
		t.Error("the checker uses a proxy")
	}
	if c.timeout != 10*time.Second {
		t.Errorf("time limit = %v, want 10 seconds", c.timeout)
	}
}

// A slow site must not keep the operator waiting.
func TestCheckEndsInTime(t *testing.T) {
	const limit = 200 * time.Millisecond
	endless := func(pause time.Duration) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			for r.Context().Err() == nil {
				if _, err := io.WriteString(w, " "); err != nil {
					return
				}
				_ = http.NewResponseController(w).Flush()
				time.Sleep(pause)
			}
		}
	}
	silent := func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }

	wantInTime := func(t *testing.T, c *Checker, method string) {
		t.Helper()
		c.timeout = limit
		start := time.Now()
		if err := c.Check(t.Context(), method, "example.com", Hash(testCode)); err == nil {
			t.Error("the code was accepted")
		}
		if took := time.Since(start); took > limit+2*time.Second {
			t.Errorf("the check took %v", took)
		}
	}
	for name, handler := range map[string]http.HandlerFunc{
		"endless body": endless(0), "one letter at a time": endless(20 * time.Millisecond), "no answer": silent,
	} {
		t.Run(name, func(t *testing.T) {
			_, c := startSite(t, "example.com", true, handler)
			wantInTime(t, c, MethodFile)
		})
	}
	t.Run("no greeting", func(t *testing.T) {
		listener, err := net.Listen("tcp", "127.0.0.1:0") // connects, then says nothing
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = listener.Close() }()
		c := newChecker(func(netip.AddrPort) error { return nil })
		connectTo(c, listener.Addr().String())
		wantInTime(t, c, MethodFile)
	})
	t.Run("no DNS answer", func(t *testing.T) {
		c := NewChecker()
		c.lookupTXT = startDNS(t, nil, nil)
		wantInTime(t, c, MethodDNS)
	})
}

// startDNS runs a small DNS server on this computer and returns a lookup that asks it through Go's own resolver.
// Without an answer function, it stays silent. It saves the names that it was asked for.
func startDNS(t *testing.T, answer func() []string, asked *atomic.Value) func(context.Context, string) ([]string, error) {
	t.Helper()
	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	go func() {
		packet := make([]byte, 1500)
		for {
			n, from, err := conn.ReadFrom(packet)
			if err != nil {
				return
			}
			if answer == nil {
				continue
			}
			// The question follows the 12-byte header: a name in parts, then its type and class.
			var name strings.Builder
			end := 12
			for packet[end] != 0 {
				length := int(packet[end])
				name.Write(packet[end+1 : end+1+length])
				name.WriteByte('.')
				end += 1 + length
			}
			end += 5
			asked.Store(name.String())

			records := answer()
			reply := append([]byte{}, packet[:2]...)
			reply = append(reply, 0x81, 0x80, 0, 1) // an answer without error to one question
			reply = binary.BigEndian.AppendUint16(reply, uint16(len(records)))
			reply = append(reply, 0, 0, 0, 0)
			if len(records) == 0 {
				reply[3] = 0x83 // no such name
			}
			reply = append(reply, packet[12:min(end, n)]...)
			for _, record := range records {
				reply = append(reply, 0xc0, 12, 0, 16, 0, 1, 0, 0, 0, 60) // the same name, TXT, for 60 seconds
				reply = binary.BigEndian.AppendUint16(reply, uint16(len(record)+1))
				reply = append(append(reply, byte(len(record))), record...)
			}
			_, _ = conn.WriteTo(reply, from)
		}
	}()
	resolver := &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return new(net.Dialer).DialContext(ctx, "udp", conn.LocalAddr().String())
	}}
	return resolver.LookupTXT
}

func TestCheckRecord(t *testing.T) {
	const right = RecordPrefix + testCode
	for name, tt := range map[string]struct {
		records []string
		found   bool
	}{
		"right":            {[]string{right}, true},
		"right one second": {[]string{"v=spf1 -all", right}, true},
		"after an old one": {[]string{RecordPrefix + strings.Repeat("0", 64), right}, true},
		"without prefix":   {[]string{testCode}, false},
		"wrong code":       {[]string{RecordPrefix + strings.Repeat("0", 64)}, false},
		"text before":      {[]string{"a " + right}, false},
		"no record":        {nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			var asked atomic.Value
			c := NewChecker()
			c.lookupTXT = startDNS(t, func() []string { return tt.records }, &asked)
			err := c.Check(t.Context(), MethodDNS, "example.com", Hash(testCode))
			if tt.found && err != nil || !tt.found && !errors.Is(err, ErrNoCode) {
				t.Errorf("error = %v, want found = %t", err, tt.found)
			}
			if got := asked.Load(); got != "_visitor-counter.example.com." {
				t.Errorf("asked for %v", got)
			}
		})
	}

	// A resolver without the final dot would also try names inside the computer's own network.
	c := NewChecker()
	var got string
	c.lookupTXT = func(_ context.Context, name string) ([]string, error) {
		got = name
		return nil, errors.New("\x1b[2Jowned")
	}
	err := c.Check(t.Context(), MethodDNS, "example.com", Hash(testCode))
	if got != "_visitor-counter.example.com." {
		t.Errorf("name = %q, want a dot at the end", got)
	}
	if err == nil || errors.Is(err, ErrNoCode) || strings.Contains(err.Error(), "\x1b") {
		t.Errorf("error = %q, want a failed lookup without control characters", err)
	}
}

func TestCheckRefusesUnknownMethod(t *testing.T) {
	if err := NewChecker().Check(t.Context(), "email", "example.com", Hash(testCode)); err == nil || !strings.Contains(err.Error(), "-method") {
		t.Errorf("error = %v, want one about -method", err)
	}
}
