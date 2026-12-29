package utils

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"syscall"
	"time"
)

// safeDownloadTimeout bounds one guarded download, redirects included.
const safeDownloadTimeout = 5 * time.Minute

// safeDownloadMaxRedirects matches the default net/http redirect limit.
const safeDownloadMaxRedirects = 10

// reservedDownloadPrefixes are ranges that are not public destinations but are
// not covered by the netip checks below: shared address space (RFC 6598),
// benchmarking (RFC 2544), reserved space, and the NAT64 well-known prefix.
// Cloud metadata addresses such as 169.254.169.254 and fd00:ec2::254 are
// link-local or unique-local and are rejected by the netip checks.
var reservedDownloadPrefixes = []netip.Prefix{
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("64:ff9b::/96"),
}

// IsRestrictedDownloadAddr reports whether addr is not a public unicast
// destination: loopback, private, unique-local, link-local (including cloud
// metadata addresses), unspecified, multicast, or otherwise reserved.
func IsRestrictedDownloadAddr(addr netip.Addr) bool {
	if !addr.IsValid() {
		return true
	}
	addr = addr.Unmap()
	if addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() || addr.IsInterfaceLocalMulticast() ||
		addr.IsMulticast() || addr.IsUnspecified() {
		return true
	}
	for _, p := range reservedDownloadPrefixes {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

func errRestrictedDownloadDestination(host string) error {
	return fmt.Errorf("refusing to download from %q: the destination is not a public address", host)
}

// checkDownloadURL rejects URLs that are not http or https, or whose host is a
// literal restricted address. Host names are checked when the connection is
// made, after DNS resolution.
func checkDownloadURL(u *url.URL) error {
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("refusing to download from %q: only http and https are allowed", u.Redacted())
	}
	host := u.Hostname()
	if host == "" {
		return fmt.Errorf("refusing to download from %q: missing host", u.Redacted())
	}
	if addr, err := netip.ParseAddr(host); err == nil && IsRestrictedDownloadAddr(addr) {
		return errRestrictedDownloadDestination(host)
	}
	return nil
}

// safeDownloadControl runs after DNS resolution, right before the socket
// connects, on the address actually being dialed. Checking here, rather than
// the host name up front, also covers redirects and DNS answers that change
// between lookups.
func safeDownloadControl(_, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return fmt.Errorf("refusing to connect to %q: %w", address, err)
	}
	if IsRestrictedDownloadAddr(ap.Addr()) {
		return errRestrictedDownloadDestination(ap.Addr().String())
	}
	return nil
}

func safeDownloadCheckRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= safeDownloadMaxRedirects {
		return fmt.Errorf("stopped after %d redirects", safeDownloadMaxRedirects)
	}
	return checkDownloadURL(req.URL)
}

// newSafeDownloadClient returns an HTTP client that connects only to public
// addresses, including after redirects. Proxies from the environment are not
// used, because a proxy would hide the real destination from the check.
func newSafeDownloadClient() *http.Client {
	dialer := &net.Dialer{
		Timeout:   30 * time.Second,
		KeepAlive: 30 * time.Second,
		Control:   safeDownloadControl,
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.DialContext = dialer.DialContext
	return &http.Client{
		Transport:     transport,
		Timeout:       safeDownloadTimeout,
		CheckRedirect: safeDownloadCheckRedirect,
	}
}

// DownloadFilePublicOnly downloads url into filepath like DownloadFile, but
// refuses destinations that resolve to loopback, private, link-local,
// metadata or other non-public addresses, both for the first request and for
// every redirect. Use it for URLs supplied by users.
func DownloadFilePublicOnly(filepath string, rawURL string) error {
	u, err := url.Parse(rawURL)
	if err != nil {
		return err
	}
	if err := checkDownloadURL(u); err != nil {
		return err
	}

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	resp, err := newSafeDownloadClient().Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("failed to get the file %d status code for %s file", resp.StatusCode, rawURL)
	}

	out, err := os.Create(filepath)
	if err != nil {
		return err
	}
	defer func() { _ = out.Close() }()

	_, err = io.Copy(out, resp.Body)
	return err
}
