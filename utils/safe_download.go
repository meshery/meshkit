package utils

import (
	"context"
	stderrors "errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"syscall"
	"time"

	"github.com/meshery/meshkit/errors"
)

// safeDownloadTimeout bounds one guarded download, redirects included.
const safeDownloadTimeout = 5 * time.Minute

// safeDownloadMaxRedirects matches the default net/http redirect limit.
const safeDownloadMaxRedirects = 10

// publicIPv6Prefix is the global unicast space. IPv6 destinations outside it,
// such as the NAT64 prefixes and site-local addresses, are not public.
var publicIPv6Prefix = netip.MustParsePrefix("2000::/3")

// reservedDownloadPrefixes are ranges that are not public destinations but are
// not covered by the other checks. Cloud metadata addresses such as
// 169.254.169.254 and fd00:ec2::254 are link-local or unique-local and are
// rejected by the netip checks.
var reservedDownloadPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),        // "this network"
	netip.MustParsePrefix("100.64.0.0/10"),    // shared address space, RFC 6598
	netip.MustParsePrefix("168.63.129.16/32"), // Azure platform endpoint
	netip.MustParsePrefix("192.0.0.0/24"),     // IETF protocol assignments
	netip.MustParsePrefix("192.0.2.0/24"),     // documentation
	netip.MustParsePrefix("192.88.99.0/24"),   // former 6to4 relay anycast
	netip.MustParsePrefix("198.18.0.0/15"),    // benchmarking, RFC 2544
	netip.MustParsePrefix("198.51.100.0/24"),  // documentation
	netip.MustParsePrefix("203.0.113.0/24"),   // documentation
	netip.MustParsePrefix("240.0.0.0/4"),      // reserved
	netip.MustParsePrefix("2001::/23"),        // IETF protocol assignments
	netip.MustParsePrefix("2001:db8::/32"),    // documentation
	netip.MustParsePrefix("2002::/16"),        // 6to4, embeds an IPv4 address
	netip.MustParsePrefix("3fff::/20"),        // documentation
}

// IsRestrictedDownloadAddr reports whether addr is not a public unicast
// destination: loopback, private, unique-local, link-local (including cloud
// metadata addresses), unspecified, multicast, or otherwise reserved.
func IsRestrictedDownloadAddr(addr netip.Addr) bool {
	if !addr.IsValid() {
		return true
	}
	// Prefix.Contains never matches a zoned address.
	addr = addr.Unmap().WithZone("")
	if addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() || addr.IsInterfaceLocalMulticast() ||
		addr.IsMulticast() || addr.IsUnspecified() ||
		(addr.Is6() && !publicIPv6Prefix.Contains(addr)) {
		return true
	}
	for _, p := range reservedDownloadPrefixes {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

const restrictedDestinationReason = "the destination is not a public address"

// checkDownloadURL rejects URLs that are not http or https, or whose host is a
// literal restricted address. Host names are checked when the connection is
// made, after DNS resolution.
func checkDownloadURL(u *url.URL) error {
	if u.Scheme != "http" && u.Scheme != "https" {
		return ErrRefusedDownload(u.Host, "only http and https are allowed")
	}
	host := u.Hostname()
	if host == "" {
		return ErrRefusedDownload(u.Host, "the URL has no host")
	}
	if addr, err := netip.ParseAddr(host); err == nil && IsRestrictedDownloadAddr(addr) {
		return ErrRefusedDownload(host, restrictedDestinationReason)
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
		return ErrRefusedDownload(address, err.Error())
	}
	if IsRestrictedDownloadAddr(ap.Addr()) {
		return ErrRefusedDownload(ap.Addr().String(), restrictedDestinationReason)
	}
	return nil
}

func safeDownloadCheckRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= safeDownloadMaxRedirects {
		return ErrDownloadFile(req.URL.Host, fmt.Errorf("stopped after %d redirects", safeDownloadMaxRedirects))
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
	// Built from scratch so that nothing an application does to
	// http.DefaultTransport can bypass the dialer. Keep-alives are off
	// because the client serves a single download.
	transport := &http.Transport{
		DialContext:         dialer.DialContext,
		ForceAttemptHTTP2:   true,
		TLSHandshakeTimeout: 10 * time.Second,
		DisableKeepAlives:   true,
	}
	return &http.Client{
		Transport:     transport,
		Timeout:       safeDownloadTimeout,
		CheckRedirect: safeDownloadCheckRedirect,
	}
}

// withoutURL drops the request URL, which may carry credentials or tokens, from
// an error returned by net/url or net/http.
func withoutURL(err error) error {
	var urlErr *url.Error
	if stderrors.As(err, &urlErr) {
		return urlErr.Err
	}
	return err
}

// DownloadFilePublicOnly downloads url into filepath like DownloadFile, but
// refuses destinations that resolve to loopback, private, link-local,
// metadata or other non-public addresses, both for the first request and for
// every redirect. Use it for URLs supplied by users.
func DownloadFilePublicOnly(filepath string, rawURL string) error {
	u, err := url.Parse(rawURL)
	if err != nil {
		return ErrDownloadFile("", withoutURL(err))
	}
	if err := checkDownloadURL(u); err != nil {
		return err
	}

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, rawURL, nil)
	if err != nil {
		return ErrDownloadFile(u.Host, withoutURL(err))
	}
	resp, err := newSafeDownloadClient().Do(req)
	if err != nil {
		// Return a refusal made while connecting or redirecting as it is,
		// so that callers can read its code.
		var coded *errors.Error
		if stderrors.As(err, &coded) {
			return coded
		}
		return ErrDownloadFile(u.Host, withoutURL(err))
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return ErrDownloadFile(u.Host, fmt.Errorf("unexpected status code %d", resp.StatusCode))
	}

	out, err := os.Create(filepath)
	if err != nil {
		return ErrCreateFile(err, filepath)
	}
	_, copyErr := io.Copy(out, resp.Body)
	closeErr := out.Close()
	if copyErr != nil {
		return ErrDownloadFile(u.Host, copyErr)
	}
	if closeErr != nil {
		return ErrWriteFile(closeErr, filepath)
	}
	return nil
}
