package access

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"time"
)

// The places where an owner can publish the code.
const (
	MethodFile = "file"
	MethodDNS  = "dns"
)

const (
	checkTimeout = 10 * time.Second // for everything, the DNS lookup included
	maxFile      = 1 << 10
	maxHeaders   = 16 << 10
)

var (
	// ErrPrivateAddress means the site's name led to the operator's own computer or network.
	ErrPrivateAddress = errors.New("the site's address is not on the public internet")
	// ErrPort means the connection would not go to the usual port for HTTPS.
	ErrPort = errors.New("only port 443 is allowed")
	// ErrNoCode means the site answered, but not with the right code.
	ErrNoCode = errors.New("the right code is not published there")
)

// Checker looks for a code where only a site's owner can publish it. It runs on the operator's computer, so it
// must not let a hostile owner reach the operator's network, or show hostile text on the operator's screen.
type Checker struct {
	client    *http.Client
	lookupTXT func(ctx context.Context, name string) ([]string, error)
	timeout   time.Duration
}

// NewChecker returns a checker that reads real sites and real DNS records.
func NewChecker() *Checker {
	return newChecker(checkTarget)
}

// newChecker takes the rule for allowed addresses, so that tests can use a server on this computer.
func newChecker(allow func(netip.AddrPort) error) *Checker {
	dialer := &net.Dialer{ControlContext: func(_ context.Context, _, address string, _ syscall.RawConn) error {
		// This is the address that is really about to be used, after DNS. So a name that shows a public address
		// first and a private one later is refused as well.
		target, err := netip.ParseAddrPort(address)
		if err != nil {
			return ErrPrivateAddress
		}
		return allow(target)
	}}
	return &Checker{
		client: &http.Client{
			// A proxy is not set, because it would choose the address to connect to.
			Transport: &http.Transport{
				DialContext:            dialer.DialContext,
				DisableCompression:     true, // a small answer could grow without end
				DisableKeepAlives:      true,
				MaxResponseHeaderBytes: maxHeaders,
			},
			// An owner whose site redirects can use DNS.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		lookupTXT: net.DefaultResolver.LookupTXT,
		timeout:   checkTimeout,
	}
}

// Check reports whether the code with this hash is published for a host. Nil means it is.
func (c *Checker) Check(ctx context.Context, method, host string, codeHash []byte) error {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	switch method {
	case MethodFile:
		return c.checkFile(ctx, FileURL(host), codeHash)
	case MethodDNS:
		return c.checkRecord(ctx, RecordName(host), codeHash)
	}
	return fmt.Errorf("-method must be %s or %s", MethodFile, MethodDNS)
}

func (c *Checker) checkFile(ctx context.Context, fileURL string, codeHash []byte) error {
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, fileURL, nil)
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	response, err := c.client.Do(r)
	if err != nil {
		return cannotRead(fileURL, err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("%s answered with status %d, not 200", fileURL, response.StatusCode)
	}
	text, err := io.ReadAll(io.LimitReader(response.Body, maxFile+1))
	if err != nil {
		return cannotRead(fileURL, err)
	}
	if len(text) > maxFile {
		return fmt.Errorf("%s is larger than %d bytes", fileURL, maxFile)
	}
	if !matches(string(text), codeHash) {
		return fmt.Errorf("%s: %w", fileURL, ErrNoCode)
	}
	return nil
}

func (c *Checker) checkRecord(ctx context.Context, name string, codeHash []byte) error {
	// The dot at the end stops the computer from trying the name inside its own network's domain.
	records, err := c.lookupTXT(ctx, name+".")
	var dnsErr *net.DNSError
	if err != nil && !(errors.As(err, &dnsErr) && dnsErr.IsNotFound) {
		return cannotRead(name, err)
	}
	for _, record := range records {
		if code, ours := strings.CutPrefix(record, RecordPrefix); ours && matches(code, codeHash) {
			return nil
		}
	}
	return fmt.Errorf("%s: %w", name, ErrNoCode)
}

// matches compares hashes in constant time, so the time taken tells nothing about the right code.
func matches(text string, codeHash []byte) bool {
	return subtle.ConstantTimeCompare(Hash(strings.TrimSpace(text)), codeHash) == 1
}

// cannotRead explains a failure. The cause can hold text from the site, such as the names in its certificate,
// so it is quoted: a terminal would obey raw control characters.
func cannotRead(place string, err error) error {
	for _, refused := range []error{ErrPrivateAddress, ErrPort} {
		if errors.Is(err, refused) {
			return fmt.Errorf("%s: %w", place, refused)
		}
	}
	if urlErr, ok := errors.AsType[*url.Error](err); ok {
		err = urlErr.Err // the rest only repeats the address
	}
	return fmt.Errorf("cannot read %s: %q", place, err.Error())
}

// checkTarget allows only the usual port for HTTPS on the public internet.
func checkTarget(target netip.AddrPort) error {
	if target.Port() != 443 {
		return ErrPort
	}
	if !isPublic(target.Addr()) {
		return ErrPrivateAddress
	}
	return nil
}

// publicIPv6 is the only range in which IPv6 addresses for the internet are given out.
var publicIPv6 = netip.MustParsePrefix("2000::/3")

// reserved blocks look public but are not, by IANA's special-purpose registries for IPv4 and IPv6. Go's own
// checks cover the others, such as 10.0.0.0/8.
var reserved = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"), // shared by an internet provider's customers
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("2001::/23"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"), // holds an IPv4 address, which could be private
	netip.MustParsePrefix("3fff::/20"),
}

// isPublic reports whether an address belongs to the public internet.
func isPublic(ip netip.Addr) bool {
	ip = ip.Unmap() // ::ffff:127.0.0.1 is 127.0.0.1
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || (ip.Is6() && !publicIPv6.Contains(ip)) {
		return false
	}
	for _, block := range reserved {
		if block.Contains(ip) {
			return false
		}
	}
	return true
}
