package utils

import (
	"bytes"
	"context"
	stderrors "errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/meshery/meshkit/errors"
)

// safeDownloadTimeout bounds one guarded download, redirects included, unless
// the caller overrides it with PublicDownloadOptions.Timeout or
// DownloadTimeoutEnv.
const safeDownloadTimeout = 5 * time.Minute

// safeDownloadMaxRedirects matches the default net/http redirect limit.
const safeDownloadMaxRedirects = 10

// AllowedInternalHostsEnv names the environment variable that opts internal
// hosts into guarded downloads. Its value is a comma-separated list of
// hostnames, IP addresses or CIDR prefixes, for example
// "charts.internal,10.0.0.0/8,fd12::1". A hostname entry matches the URL host
// exactly (case-insensitive). An IP or CIDR entry matches the addresses the
// host resolves to. Entries let a guarded download reach loopback, private and
// other non-public destinations, but cloud metadata addresses stay blocked
// in every case, including when an entry names the metadata address itself.
// The variable is unset by default, so only public destinations are reachable.
const AllowedInternalHostsEnv = "MESHKIT_ALLOWED_INTERNAL_HOSTS"

// DownloadTimeoutEnv names an optional environment variable that overrides the
// default 5-minute cap on one guarded download. Its value is a Go duration
// such as "90s" or "10m". PublicDownloadOptions.Timeout takes precedence.
const DownloadTimeoutEnv = "MESHKIT_DOWNLOAD_TIMEOUT"

// safeDownloadMaxBytes bounds the decoded response body of one guarded download.
const safeDownloadMaxBytes int64 = 100 << 20

// DownloadMaxBytesEnv names an optional environment variable that overrides the
// default 100 MiB limit on the response body of one guarded download. Its value
// is a positive number of bytes, up to 9223372036854775806.
// PublicDownloadOptions.MaxBytes takes precedence. A larger response fails
// with an error and is not returned truncated.
const DownloadMaxBytesEnv = "MESHKIT_DOWNLOAD_MAX_BYTES"

// PublicDownloadOptions configures a guarded download. The zero value uses
// AllowedInternalHostsEnv, DownloadTimeoutEnv, DownloadMaxBytesEnv and the
// default timeout and size limits.
type PublicDownloadOptions struct {
	// AllowedInternalHosts adds hostnames, IP addresses or CIDR prefixes that
	// may be reached even when they are private or internal. They are combined
	// with AllowedInternalHostsEnv and follow the same metadata rule.
	AllowedInternalHosts []string

	// Timeout bounds one download, redirects included. Zero or negative means
	// the DownloadTimeoutEnv value, or 5 minutes when that is unset.
	Timeout time.Duration

	// MaxBytes bounds the decoded response body in bytes. Zero means the
	// DownloadMaxBytesEnv value, or 100 MiB when that is unset. A negative
	// value is invalid.
	MaxBytes int64
}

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

// metadataDownloadAddrs are cloud metadata and platform endpoints. They, and
// the NAT64 and 6to4 addresses that lead to them, stay blocked regardless of
// any allowlist entry.
var metadataDownloadAddrs = []netip.Addr{
	netip.MustParseAddr("169.254.169.254"),    // AWS, GCP, Azure, OpenStack, DigitalOcean
	netip.MustParseAddr("fd00:ec2::254"),      // AWS IPv6
	netip.MustParseAddr("169.254.170.2"),      // AWS ECS task credentials
	netip.MustParseAddr("169.254.170.23"),     // AWS EKS Pod Identity
	netip.MustParseAddr("fd00:ec2::23"),       // AWS EKS Pod Identity IPv6
	netip.MustParseAddr("fd20:ce::254"),       // GCP IPv6
	netip.MustParseAddr("192.0.0.192"),        // Oracle Cloud
	netip.MustParseAddr("fd00:c1::a9fe:a9fe"), // Oracle Cloud IPv6
	netip.MustParseAddr("168.63.129.16"),      // Azure platform
	netip.MustParseAddr("100.100.100.200"),    // Alibaba Cloud
	netip.MustParseAddr("169.254.0.23"),       // Tencent Cloud
	netip.MustParseAddr("169.254.42.42"),      // Scaleway
	netip.MustParseAddr("fd00:42::42"),        // Scaleway IPv6
	netip.MustParseAddr("fe80::a9fe:a9fe"),    // OpenStack IPv6
	netip.MustParseAddr("fd00:a9fe:a9fe::1"),  // Akamai (Linode) IPv6
}

// ipv4EmbeddingLayouts are the IPv6 ranges that deliver to an IPv4 address
// carried inside them, with the byte positions of that address. The local-use
// NAT64 range has one layout per prefix length of RFC 6052.
var ipv4EmbeddingLayouts = []struct {
	prefix netip.Prefix
	at     [4]int
}{
	{netip.MustParsePrefix("64:ff9b::/96"), [4]int{12, 13, 14, 15}},
	{netip.MustParsePrefix("64:ff9b:1::/48"), [4]int{6, 7, 9, 10}},
	{netip.MustParsePrefix("64:ff9b:1::/48"), [4]int{7, 9, 10, 11}},
	{netip.MustParsePrefix("64:ff9b:1::/48"), [4]int{9, 10, 11, 12}},
	{netip.MustParsePrefix("64:ff9b:1::/48"), [4]int{12, 13, 14, 15}},
	{netip.MustParsePrefix("2002::/16"), [4]int{2, 3, 4, 5}},
}

func isMetadataDownloadAddr(addr netip.Addr) bool {
	addr = addr.Unmap().WithZone("")
	if slices.Contains(metadataDownloadAddrs, addr) {
		return true
	}
	b := addr.As16()
	for _, l := range ipv4EmbeddingLayouts {
		if l.prefix.Contains(addr) &&
			slices.Contains(metadataDownloadAddrs, netip.AddrFrom4([4]byte{b[l.at[0]], b[l.at[1]], b[l.at[2]], b[l.at[3]]})) {
			return true
		}
	}
	return false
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

const restrictedDestinationReason = "the destination is not a public address and is not listed in " + AllowedInternalHostsEnv

// downloadPolicy is the allowlist a guarded download applies.
type downloadPolicy struct {
	hosts    map[string]bool
	addrs    map[netip.Addr]bool
	prefixes []netip.Prefix
}

func normalizeHost(host string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
}

func newDownloadPolicy(entries []string) *downloadPolicy {
	p := &downloadPolicy{
		hosts: map[string]bool{},
		addrs: map[netip.Addr]bool{},
	}
	for _, raw := range entries {
		entry := strings.TrimSpace(raw)
		if entry == "" {
			continue
		}
		if prefix, err := netip.ParsePrefix(entry); err == nil {
			prefix = netip.PrefixFrom(prefix.Addr().Unmap().WithZone(""), prefix.Bits()-(prefix.Addr().BitLen()-prefix.Addr().Unmap().BitLen()))
			if !prefix.IsValid() {
				continue
			}
			prefix = prefix.Masked()
			p.prefixes = append(p.prefixes, prefix)
			continue
		}
		if addr, err := netip.ParseAddr(strings.Trim(entry, "[]")); err == nil {
			addr = addr.Unmap().WithZone("")
			p.addrs[addr] = true
			continue
		}
		p.hosts[normalizeHost(entry)] = true
	}
	return p
}

func downloadPolicyFromEnv(opts PublicDownloadOptions) *downloadPolicy {
	entries := strings.Split(os.Getenv(AllowedInternalHostsEnv), ",")
	entries = append(entries, opts.AllowedInternalHosts...)
	return newDownloadPolicy(entries)
}

func (p *downloadPolicy) covers(addr netip.Addr) bool {
	if p.addrs[addr] {
		return true
	}
	for _, prefix := range p.prefixes {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}

// allowsAddr reports whether a destination address may be reached for host.
func (p *downloadPolicy) allowsAddr(host string, addr netip.Addr) bool {
	if !addr.IsValid() {
		return false
	}
	addr = addr.Unmap().WithZone("")
	if isMetadataDownloadAddr(addr) {
		return false
	}
	if !IsRestrictedDownloadAddr(addr) {
		return true
	}
	return p.hosts[normalizeHost(host)] || p.covers(addr)
}

// lookupDownloadHost resolves host names for the pre-request check. Tests
// replace it.
var lookupDownloadHost = func(ctx context.Context, host string) ([]netip.Addr, error) {
	return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
}

// checkDownloadURL rejects URLs that are not http or https, or whose host is a
// literal restricted address that the policy does not allow.
func (p *downloadPolicy) checkDownloadURL(u *url.URL) error {
	if u.Scheme != "http" && u.Scheme != "https" {
		return ErrRefusedDownload(u.Host, "only http and https are allowed")
	}
	host := u.Hostname()
	if host == "" {
		return ErrRefusedDownload(u.Host, "the URL has no host")
	}
	if addr, err := netip.ParseAddr(host); err == nil && !p.allowsAddr(host, addr) {
		return ErrRefusedDownload(host, restrictedDestinationReason)
	}
	return nil
}

// checkResolvedHost resolves a URL host and applies the policy to every
// address it resolves to. It runs before each request, which matters when the
// request goes through a proxy: the dial then reaches the proxy, not the
// destination, so the dial-time check cannot see the destination. The proxy
// does the final resolution, so a DNS answer that changes between this check
// and the proxy's lookup is outside meshkit's control.
func (p *downloadPolicy) checkResolvedHost(ctx context.Context, u *url.URL) error {
	if err := p.checkDownloadURL(u); err != nil {
		return err
	}
	host := u.Hostname()
	if _, err := netip.ParseAddr(host); err == nil {
		return nil
	}
	addrs, err := lookupDownloadHost(ctx, host)
	if err != nil {
		return ErrDownloadFile(host, fmt.Errorf("resolving the host failed: %w", withoutURL(err)))
	}
	if len(addrs) == 0 {
		return ErrDownloadFile(host, stderrors.New("the host resolved to no addresses"))
	}
	for _, addr := range addrs {
		if !p.allowsAddr(host, addr) {
			return ErrRefusedDownload(host, restrictedDestinationReason)
		}
	}
	return nil
}

type downloadHostKey struct{}

// checkDialed runs after DNS resolution, right before the socket connects, on
// the address actually being dialed. On a direct connection that is the
// destination, so this also covers DNS answers that change between lookups.
// When a proxy is used, the dialed address is the proxy, which the operator
// configured, and the destination was checked before the request.
func (p *downloadPolicy) checkDialed(address, host string) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return ErrRefusedDownload(address, err.Error())
	}
	if !p.allowsAddr(host, ap.Addr()) {
		return ErrRefusedDownload(ap.Addr().String(), restrictedDestinationReason)
	}
	return nil
}

type proxyDialKey struct{}

// guardedTransport checks every request URL, including redirects, against the
// policy before sending it, and marks proxy dials so the dial-time check does
// not apply the destination policy to the proxy itself.
type guardedTransport struct {
	base   *http.Transport
	policy *downloadPolicy
	proxy  func(*http.Request) (*url.URL, error)
}

func (g *guardedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if err := g.policy.checkResolvedHost(req.Context(), req.URL); err != nil {
		return nil, err
	}
	proxyURL, err := g.proxy(req)
	if err != nil {
		return nil, ErrDownloadFile(req.URL.Host, fmt.Errorf("reading the proxy configuration failed: %w", err))
	}
	ctx := context.WithValue(req.Context(), downloadHostKey{}, req.URL.Hostname())
	if proxyURL != nil {
		ctx = context.WithValue(ctx, proxyDialKey{}, true)
	}
	req = req.Clone(ctx)
	return g.base.RoundTrip(req)
}

func (p *downloadPolicy) checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= safeDownloadMaxRedirects {
		return ErrDownloadFile(req.URL.Host, fmt.Errorf("stopped after %d redirects", safeDownloadMaxRedirects))
	}
	return p.checkDownloadURL(req.URL)
}

type limitedDownloadBody struct {
	io.Reader
	io.Closer
}

// downloadSizeReader returns an error instead of silently truncating a body
// larger than the limit. A body exactly as large as the limit succeeds.
type downloadSizeReader struct {
	reader io.Reader
	host   string
	limit  int64
	read   int64
}

func (r *downloadSizeReader) Read(buf []byte) (int, error) {
	remaining := r.limit - r.read + 1
	if int64(len(buf)) > remaining {
		buf = buf[:remaining]
	}
	n, err := r.reader.Read(buf)
	if int64(n) > r.limit-r.read {
		allowed := int(r.limit - r.read)
		r.read = r.limit
		return allowed, ErrDownloadFile(r.host, fmt.Errorf("response exceeds the download size limit of %d bytes", r.limit))
	}
	r.read += int64(n)
	return n, err
}

func downloadMaxBytes(opts PublicDownloadOptions) (int64, error) {
	if opts.MaxBytes < 0 || opts.MaxBytes == math.MaxInt64 {
		return 0, ErrDownloadFile("", fmt.Errorf("download size limit must be a positive number of bytes less than %d", int64(math.MaxInt64)))
	}
	if opts.MaxBytes > 0 {
		return opts.MaxBytes, nil
	}
	if v := strings.TrimSpace(os.Getenv(DownloadMaxBytesEnv)); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n <= 0 || n == math.MaxInt64 {
			return 0, ErrDownloadFile("", fmt.Errorf("%s must be a positive number of bytes less than %d", DownloadMaxBytesEnv, int64(math.MaxInt64)))
		}
		return n, nil
	}
	return safeDownloadMaxBytes, nil
}

func downloadTimeout(opts PublicDownloadOptions) (time.Duration, error) {
	if opts.Timeout > 0 {
		return opts.Timeout, nil
	}
	if v := strings.TrimSpace(os.Getenv(DownloadTimeoutEnv)); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			return 0, ErrDownloadFile("", fmt.Errorf("%s must be a positive Go duration such as 90s or 10m", DownloadTimeoutEnv))
		}
		return d, nil
	}
	return safeDownloadTimeout, nil
}

// newSafeDownloadClient returns an HTTP client that connects only to public
// addresses, or to internal destinations the policy allows, including after
// redirects. Proxies from HTTP_PROXY, HTTPS_PROXY and NO_PROXY are honored.
// When a proxy is used, the connection goes to the proxy and the destination
// is checked by resolving it before the request.
func newSafeDownloadClient(p *downloadPolicy, timeout time.Duration) *http.Client {
	return newSafeDownloadClientWithProxy(p, timeout, http.ProxyFromEnvironment)
}

func newSafeDownloadClientWithProxy(p *downloadPolicy, timeout time.Duration, proxy func(*http.Request) (*url.URL, error)) *http.Client {
	direct := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	// Built from scratch so that nothing an application does to
	// http.DefaultTransport can bypass the dialer. Keep-alives are off
	// because the client serves a single download.
	transport := &http.Transport{
		Proxy: proxy,
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			if viaProxy, _ := ctx.Value(proxyDialKey{}).(bool); viaProxy {
				return direct.DialContext(ctx, network, address)
			}
			host, _ := ctx.Value(downloadHostKey{}).(string)
			d := net.Dialer{
				Timeout:   30 * time.Second,
				KeepAlive: 30 * time.Second,
				Control: func(_, address string, _ syscall.RawConn) error {
					return p.checkDialed(address, host)
				},
			}
			return d.DialContext(ctx, network, address)
		},
		ForceAttemptHTTP2:   true,
		TLSHandshakeTimeout: 10 * time.Second,
		DisableKeepAlives:   true,
	}
	return &http.Client{
		Transport:     &guardedTransport{base: transport, policy: p, proxy: proxy},
		Timeout:       timeout,
		CheckRedirect: p.checkRedirect,
	}
}

// withoutURL drops the request URL, which may carry credentials or tokens, from
// an error returned by net/url or net/http.
func withoutURL(err error) error {
	var urlErr *url.Error
	if stderrors.As(err, &urlErr) {
		return urlErr.Err
	}
	var dnsErr *net.DNSError
	if stderrors.As(err, &dnsErr) {
		return dnsErr
	}
	return err
}

// guardedGet performs a guarded GET and returns the response. The caller
// closes the body.
func guardedGet(rawURL string, opts PublicDownloadOptions) (*http.Response, string, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, "", ErrDownloadFile("", withoutURL(err))
	}
	policy := downloadPolicyFromEnv(opts)
	if err := policy.checkDownloadURL(u); err != nil {
		return nil, u.Host, err
	}
	timeout, err := downloadTimeout(opts)
	if err != nil {
		return nil, u.Host, err
	}
	maxBytes, err := downloadMaxBytes(opts)
	if err != nil {
		return nil, u.Host, err
	}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, u.Host, ErrDownloadFile(u.Host, withoutURL(err))
	}
	resp, err := newSafeDownloadClient(policy, timeout).Do(req)
	if err != nil {
		// Return a refusal made while connecting, resolving or redirecting as
		// it is, so that callers can read its code.
		var coded *errors.Error
		if stderrors.As(err, &coded) {
			return nil, u.Host, coded
		}
		return nil, u.Host, ErrDownloadFile(u.Host, withoutURL(err))
	}
	if resp.StatusCode == http.StatusOK {
		if resp.ContentLength > maxBytes {
			_ = resp.Body.Close()
			return nil, u.Host, ErrDownloadFile(u.Host, fmt.Errorf("response exceeds the download size limit of %d bytes", maxBytes))
		}
		resp.Body = limitedDownloadBody{
			Reader: &downloadSizeReader{reader: resp.Body, host: u.Host, limit: maxBytes},
			Closer: resp.Body,
		}
	}
	return resp, u.Host, nil
}

// DownloadFilePublicOnly downloads url into filepath like DownloadFile, but
// refuses destinations that resolve to loopback, private, link-local,
// metadata or other non-public addresses, both for the first request and for
// every redirect, unless the destination is allowed by
// MESHKIT_ALLOWED_INTERNAL_HOSTS. Cloud metadata addresses stay blocked even
// when allowlisted. HTTP_PROXY, HTTPS_PROXY and NO_PROXY are honored.
// Behind a proxy the destination host must still resolve locally, or the
// download is refused.
// Use it for URLs supplied by users.
func DownloadFilePublicOnly(filepath string, rawURL string) error {
	return DownloadFilePublicOnlyWithOptions(filepath, rawURL, PublicDownloadOptions{})
}

// DownloadFilePublicOnlyWithOptions is DownloadFilePublicOnly with a
// programmatic allowlist, timeout and response size limit.
func DownloadFilePublicOnlyWithOptions(filepath string, rawURL string, opts PublicDownloadOptions) error {
	resp, host, err := guardedGet(rawURL, opts)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return ErrDownloadFile(host, fmt.Errorf("unexpected status code %d", resp.StatusCode))
	}

	out, err := os.Create(filepath)
	if err != nil {
		return ErrCreateFile(err, filepath)
	}
	_, copyErr := io.Copy(out, resp.Body)
	closeErr := out.Close()
	if copyErr != nil {
		_ = os.Remove(filepath)
		return ErrDownloadFile(host, copyErr)
	}
	if closeErr != nil {
		_ = os.Remove(filepath)
		return ErrWriteFile(closeErr, filepath)
	}
	return nil
}

// ReadRemoteFilePublicOnly reads a remote file like ReadRemoteFile, with the
// same destination rules as DownloadFilePublicOnly. A 404 answer returns
// ErrRemoteFileNotFound and any other non-200 answer returns
// ErrReadingRemoteFile.
func ReadRemoteFilePublicOnly(rawURL string) (string, error) {
	return ReadRemoteFilePublicOnlyWithOptions(rawURL, PublicDownloadOptions{})
}

// ReadRemoteFilePublicOnlyWithOptions is ReadRemoteFilePublicOnly with a
// programmatic allowlist, timeout and response size limit.
func ReadRemoteFilePublicOnlyWithOptions(rawURL string, opts PublicDownloadOptions) (string, error) {
	resp, host, err := guardedGet(rawURL, opts)
	if err != nil {
		return " ", err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusNotFound {
		return " ", ErrRemoteFileNotFound(host)
	}
	if resp.StatusCode != http.StatusOK {
		return " ", ErrReadingRemoteFile(fmt.Errorf("unexpected status %d from %s", resp.StatusCode, host))
	}
	buf := new(bytes.Buffer)
	if _, err := io.Copy(buf, resp.Body); err != nil {
		var coded *errors.Error
		if stderrors.As(err, &coded) {
			return " ", coded
		}
		return " ", ErrReadingRemoteFile(err)
	}
	return buf.String(), nil
}
