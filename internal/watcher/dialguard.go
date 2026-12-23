package watcher

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/distribution/reference"
	"github.com/go-git/go-git/v5/plumbing/transport"
	"github.com/go-git/go-git/v5/plumbing/transport/client"
	githttp "github.com/go-git/go-git/v5/plumbing/transport/http"
	"go.uber.org/zap"

	"github.com/qooqapp/qooq/pkg/tenancy"
)

// Outbound connections made on a tenant's behalf.
//
// What a tenant writes is a name; what the watcher connects to is whatever that
// name resolves to at the moment of the connection. Checking the written host
// (the external manager does) is not enough: 127.0.0.1.nip.io, a name whose DNS
// answer changes between the check and the clone, or a public URL answering
// with a redirect all end with the watcher connecting to its own loopback, the
// cloud metadata address or a service on the node's private network — and
// handing the response back as a build log or a "repository not found".
//
// So for a tenant the check happens where the address is final: in the
// dialer's Control hook, on the IP the socket is about to connect to.
// Redirects are not followed at all (a redirect is a second destination nobody
// checked), and no proxy is used (a proxy would do the dialling instead).
//
// The offline product is not affected: a single-user watcher clones from its
// own LAN or loopback all the time, and its targets are the operator's own.

// errBlockedAddress is a tenant connection refused because of where it leads.
// A repository/settings error: it counts towards the give-up limit like any
// other "this repository cannot be fetched".
var errBlockedAddress = errors.New("resolves to a loopback, private, link-local or otherwise internal address, " +
	"which this watcher does not connect to for a shared-node namespace")

// 100.64.0.0/10 is RFC 6598 shared address space; on cloud networks it is often
// where the provider's internal services live. "This network" (0.0.0.0/8) is
// reachable as the local host on Linux.
//
// The rest are ranges that are never a public registry or git host: IETF
// protocol assignments (192.0.0.0/24), benchmarking (198.18.0.0/15), the
// reserved 240.0.0.0/4 (broadcast included), deprecated IPv4-compatible IPv6
// (::/96), deprecated site-local (fec0::/10) and local-use NAT64
// (64:ff9b:1::/48). Teredo (2001::/32) is refused whole: it tunnels to an
// IPv4 address, and no tenant git host or registry needs it.
var blockedPrefixes = []netip.Prefix{
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("::/96"),
	netip.MustParsePrefix("fec0::/10"),
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("2001::/32"), // Teredo: tunnels to an IPv4 address
}

// Prefixes that carry an IPv4 address inside an IPv6 one, which the network
// may translate into a connection to that IPv4 address: well-known NAT64
// (the last 32 bits) and 6to4 (bits 16-47). The embedded address is judged.
var (
	nat64Prefix = netip.MustParsePrefix("64:ff9b::/96")
	sixToFour   = netip.MustParsePrefix("2002::/16")
)

// blockedIP reports whether a tenant connection must not go to ip. IPv4-mapped
// IPv6 (::ffff:127.0.0.1) is judged as the IPv4 address it is, as are the
// IPv4 addresses embedded in NAT64 and 6to4 addresses.
func blockedIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsValid() {
		return true
	}
	if ip.Is6() {
		b := ip.As16()
		switch {
		case nat64Prefix.Contains(ip):
			return blockedIP(netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]}))
		case sixToFour.Contains(ip):
			return blockedIP(netip.AddrFrom4([4]byte{b[2], b[3], b[4], b[5]}))
		}
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsUnspecified() ||
		ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsInterfaceLocalMulticast() || ip.IsMulticast() {
		return true
	}
	for _, p := range blockedPrefixes {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

// errCannotResolve is a lookup failure as a tenant sees it. The resolver's
// own error is logged, not returned: Go's resolver names the DNS server it
// asked, which is an address inside the network.
func errCannotResolve(host string, err error) error {
	zap.L().Warn("tenant address check: lookup failed", zap.String("host", host), zap.Error(err))
	return fmt.Errorf("cannot resolve %s", host)
}

// checkDialAddress is the Control hook's judgement of "ip:port". A variable
// only so a test can let one loopback test server through and prove a
// later, different hop is still refused.
var checkDialAddress = func(network, address string) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		// Control is only ever handed a literal address; anything else is
		// not something this check can vouch for.
		return errBlockedAddress
	}
	if blockedIP(ap.Addr()) {
		return errBlockedAddress
	}
	return nil
}

// addrResolver is the part of *net.Resolver the guard uses. Swappable so a
// test can make a name resolve to a loopback test server without DNS.
type addrResolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

var tenantResolver addrResolver = net.DefaultResolver

// guardedDialContext resolves host through tenantResolver and dials each
// address in turn, each through a dialer whose Control hook checks the
// address actually being connected to. The error never names the address a
// name resolved to: telling a tenant what is inside the network is half of
// what this guard is for.
func guardedDialContext(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	var addrs []netip.Addr
	if ip, perr := netip.ParseAddr(host); perr == nil {
		addrs = []netip.Addr{ip}
	} else {
		addrs, err = tenantResolver.LookupNetIP(ctx, "ip", host)
		if err != nil {
			return nil, errCannotResolve(host, err)
		}
	}
	// Every answer is judged before any is dialled: a name that resolves to
	// both a public and an internal address is how a rebinding attack
	// hedges, and dialling in order would connect to whichever came first.
	for _, ip := range addrs {
		if errors.Is(checkDialAddress(network, net.JoinHostPort(ip.Unmap().String(), port)), errBlockedAddress) {
			return nil, fmt.Errorf("host %s %w", host, errBlockedAddress)
		}
	}
	d := &net.Dialer{
		Timeout:   30 * time.Second,
		KeepAlive: 30 * time.Second,
		Control: func(network, address string, _ syscall.RawConn) error {
			return checkDialAddress(network, address)
		},
	}
	var firstErr error
	for _, ip := range addrs {
		conn, derr := d.DialContext(ctx, network, net.JoinHostPort(ip.Unmap().String(), port))
		if derr == nil {
			return conn, nil
		}
		if errors.Is(derr, errBlockedAddress) {
			// The Control hook: the address actually being connected to.
			return nil, fmt.Errorf("host %s %w", host, errBlockedAddress)
		}
		if firstErr == nil {
			firstErr = derr
		}
	}
	if firstErr == nil {
		firstErr = fmt.Errorf("resolve %s: no addresses", host)
	}
	return nil, firstErr
}

// newGuardedHTTPClient is the http.Client every tenant git request goes
// through: guarded dialing, no redirects, no proxy.
func newGuardedHTTPClient() *http.Client {
	tr := &http.Transport{
		Proxy:                 nil,
		DialContext:           guardedDialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          100,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
	return &http.Client{
		Transport: budgetTransport{inner: tr},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// A tenant's clone is also capped in size: a repository (or a server posing
// as one) that streams without end would otherwise fill the node's disk or
// memory before any timeout fires. The cap is on what the guarded client
// reads — the response bodies, summed over every request one clone or
// ls-remote makes — and travels in the request context, since the client is
// shared by every tenant clone in the process. Only the guarded client reads
// it: the operator's own clones are not capped.

type cloneBudgetKey struct{}

type cloneBudget struct {
	limit int64
	used  atomic.Int64
}

// errCloneTooLarge is a tenant fetch that read past git.max_clone_bytes.
type errCloneTooLarge struct{ limit int64 }

func (e errCloneTooLarge) Error() string {
	return fmt.Sprintf("the repository is larger than the %d bytes a clone may download here (git.max_clone_bytes); "+
		"keep large files out of it (build artifacts, media, datasets)", e.limit)
}

// errCheckoutTooLarge is a tenant clone whose files would take more than
// git.max_clone_bytes once checked out, however small the download was.
type errCheckoutTooLarge struct{ limit int64 }

func (e errCheckoutTooLarge) Error() string {
	return fmt.Sprintf("the repository's files add up to more than the %d bytes a checkout may write here (git.max_clone_bytes); "+
		"keep large files out of it (build artifacts, media, datasets)", e.limit)
}

// errCheckoutTooManyFiles is a tenant clone with more files than a checkout
// may create here.
type errCheckoutTooManyFiles struct{ limit int }

func (e errCheckoutTooManyFiles) Error() string {
	return fmt.Sprintf("the repository has more than %d files, more than a checkout may create here; "+
		"keep generated files and dependencies (node_modules, vendor) out of it", e.limit)
}

// withCloneBudget makes the guarded requests made under ctx share one byte
// budget of limit. limit <= 0 leaves ctx unchanged.
func withCloneBudget(ctx context.Context, limit int64) context.Context {
	if limit <= 0 {
		return ctx
	}
	return context.WithValue(ctx, cloneBudgetKey{}, &cloneBudget{limit: limit})
}

type budgetTransport struct{ inner http.RoundTripper }

func (b budgetTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := b.inner.RoundTrip(req)
	if err != nil {
		return resp, err
	}
	if budget, ok := req.Context().Value(cloneBudgetKey{}).(*cloneBudget); ok {
		resp.Body = &budgetReader{ReadCloser: resp.Body, budget: budget}
	}
	return resp, nil
}

type budgetReader struct {
	io.ReadCloser
	budget *cloneBudget
}

func (r *budgetReader) Read(p []byte) (int, error) {
	n, err := r.ReadCloser.Read(p)
	if r.budget.used.Add(int64(n)) > r.budget.limit {
		return 0, errCloneTooLarge{limit: r.budget.limit}
	}
	return n, err
}

// go-git picks a transport by URL scheme from a process-wide table
// (client.Protocols) and has no per-clone way to pass one. Replacing the
// http/https entries would change every clone in the process, offline
// targets included. Instead the guarded transport is registered under two
// schemes of its own; a tenant's URL is rewritten to them for the call
// (tenantRepoURL), and the transport rewrites the endpoint back to http/https
// before any request is made, so what goes on the wire — and what appears in
// go-git's errors — is the URL the tenant wrote.
const (
	guardedSchemePrefix = "qooq-guarded-"
)

type guardedGitTransport struct {
	inner    transport.Transport
	protocol string
}

func (g guardedGitTransport) endpoint(ep *transport.Endpoint) *transport.Endpoint {
	cp := *ep
	cp.Protocol = g.protocol
	return &cp
}

func (g guardedGitTransport) NewUploadPackSession(ep *transport.Endpoint, auth transport.AuthMethod) (transport.UploadPackSession, error) {
	return g.inner.NewUploadPackSession(g.endpoint(ep), auth)
}

func (g guardedGitTransport) NewReceivePackSession(ep *transport.Endpoint, auth transport.AuthMethod) (transport.ReceivePackSession, error) {
	return g.inner.NewReceivePackSession(g.endpoint(ep), auth)
}

func init() {
	// FollowRedirects as go-git's policy only so that go-git does not reject
	// the redirect itself with an error naming its target; the client's
	// CheckRedirect then stops at the redirect response, which go-git
	// reports as an unexpected status.
	inner := githttp.NewClientWithOptions(newGuardedHTTPClient(), &githttp.ClientOptions{
		RedirectPolicy: githttp.FollowRedirects,
	})
	for _, p := range []string{"http", "https"} {
		client.InstallProtocol(guardedSchemePrefix+p, guardedGitTransport{inner: inner, protocol: p})
	}
}

// isTenantSource reports whether t's repository is fetched for a shared-node
// namespace. A stack's own repository has no deploy spec; its namespace is
// the stack's name (sourceNamespace).
func isTenantSource(t *Target) bool {
	ns := t.sourceNamespace
	if ns == "" {
		ns = namespaceOf(t)
	}
	return tenancy.IsTenant(ns)
}

// repoURLFor is the URL go-git is given for t: t.RepoURL itself, except for a
// tenant, whose http(s) URL is moved onto the guarded transport and whose
// ssh:// (scp-style included) and git:// URLs are refused. file:// dials
// nothing and is left to checkRepoURLAllowed (untrusted_repos).
//
// ssh is refused rather than guarded: go-git's ssh transport dials through
// its own process-wide dialer with no per-call hook, and on a shared node the
// external manager only admits https anyway. A rule that is never exercised
// by a legitimate tenant is better as a refusal than as a second code path.
func repoURLFor(t *Target) (string, error) {
	if !isTenantSource(t) {
		return t.RepoURL, nil
	}
	raw := strings.TrimSpace(t.RepoURL)
	ep, err := transport.NewEndpoint(raw)
	if err != nil {
		return "", fmt.Errorf("repo_url: %w", err)
	}
	switch ep.Protocol {
	case "http", "https":
	case "file":
		return t.RepoURL, nil
	default:
		return "", fmt.Errorf("repo_url: a shared-node namespace can only clone over https:// or http://, not %s", ep.Protocol)
	}
	i := strings.Index(raw, "://")
	if i < 0 {
		return "", fmt.Errorf("repo_url: a shared-node namespace can only clone over https:// or http://")
	}
	return guardedSchemePrefix + ep.Protocol + raw[i:], nil
}

// imageRegistryHost is the registry an image reference is pulled from, as
// Docker decides it (distribution/reference, the parser Docker itself uses:
// a first component with ".", ":", an upper-case letter, or "localhost" is a
// registry). Docker Hub is "". The port, if any, is dropped.
func imageRegistryHost(ref string) (string, error) {
	domain, err := imageRegistryDomain(ref)
	if err != nil {
		return "", err
	}
	if domain == "docker.io" {
		return "", nil
	}
	if host, _, err := net.SplitHostPort(domain); err == nil {
		return strings.Trim(host, "[]"), nil
	}
	return strings.Trim(domain, "[]"), nil
}

// imageRegistryDomain is the registry part of an image reference as
// distribution/reference gives it: host or host:port, "docker.io" for Docker
// Hub (so "nginx" is docker.io).
func imageRegistryDomain(ref string) (string, error) {
	named, err := reference.ParseNormalizedNamed(strings.TrimSpace(ref))
	if err != nil {
		return "", fmt.Errorf("image reference %q: %w", ref, err)
	}
	return reference.Domain(named), nil
}

// checkImageRegistryAllowed refuses a tenant's image whose registry is, or
// resolves to, an internal address, before qooqd is asked to contact it.
//
// qooqd (and the Docker daemon behind it) resolves the name again when it
// pulls, so this cannot close a rebinding window the way the git dialer does;
// what it does stop is the plain case — a registry name pointing inside the
// network — which is the one that needs no timing at all. Offline targets are
// not checked: a local registry on the LAN is ordinary there.
//
// With tenant.allowed_registries set (registryallow.go), a registry not on
// the list is refused first, before any lookup; that is what closes the
// rebinding window. One on the list is still address-checked below.
func checkImageRegistryAllowed(ctx context.Context, allowed registryAllowlist, namespace, ref string) error {
	if !tenancy.IsTenant(namespace) {
		return nil
	}
	domain, err := imageRegistryDomain(ref)
	if err != nil {
		return err
	}
	if !allowed.allows(domain) {
		return fmt.Errorf("registry %q is not in %s", strings.ToLower(domain), configTenantAllowedRegistries)
	}
	host, err := imageRegistryHost(ref)
	if err != nil {
		return err
	}
	if host == "" {
		return nil // Docker Hub
	}
	if strings.EqualFold(host, "localhost") {
		return fmt.Errorf("image registry %s %w", host, errBlockedAddress)
	}
	var addrs []netip.Addr
	if ip, err := netip.ParseAddr(host); err == nil {
		addrs = []netip.Addr{ip}
	} else {
		lctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		addrs, err = tenantResolver.LookupNetIP(lctx, "ip", host)
		if err != nil {
			// Not knowing is not the same as "the image is wrong": a DNS
			// blip must not count towards giving the target up. But it is
			// not let through either — qooqd's own lookup a moment later is
			// exactly what this check cannot see.
			return notTheRepository(fmt.Errorf("image registry: %w", errCannotResolve(host, err)))
		}
	}
	for _, ip := range addrs {
		if blockedIP(ip) {
			return fmt.Errorf("image registry %s %w", host, errBlockedAddress)
		}
	}
	return nil
}
