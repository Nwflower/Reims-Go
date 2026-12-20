package fastnat

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"strings"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

const (
	dnsDefaultTTL    = 60
	maxDNSWireSize   = 4096
	maxDNSConcurrent = 64
)

type dnsProxy struct {
	servers  []netip.Addr
	resolver *net.Resolver
	dialUDP  func(ctx context.Context, addr string) (net.Conn, error)
	timeout  time.Duration
	sem      chan struct{}
}

func newDNSProxy(cfg Config) *dnsProxy {
	servers := make([]netip.Addr, len(cfg.DNSServers))
	copy(servers, cfg.DNSServers)
	return &dnsProxy{
		servers:  servers,
		resolver: cfg.Resolver,
		dialUDP:  cfg.DialUDP,
		timeout:  cfg.DNSTimeout,
		sem:      make(chan struct{}, maxDNSConcurrent),
	}
}

func (p *dnsProxy) handleQuery(ctx context.Context, raw []byte) ([]byte, error) {
	if len(raw) < 12 || len(raw) > maxDNSWireSize {
		return nil, errors.New("fastnat: invalid DNS query length")
	}
	select {
	case p.sem <- struct{}{}:
		defer func() { <-p.sem }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}

	qCtx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()

	if len(p.servers) > 0 {
		return p.forwardUpstream(qCtx, raw)
	}
	return p.resolveHost(qCtx, raw)
}

func (p *dnsProxy) forwardUpstream(ctx context.Context, raw []byte) ([]byte, error) {
	var lastErr error
	for i, srv := range p.servers {
		remaining := len(p.servers) - i
		perServer := p.timeout
		if dl, ok := ctx.Deadline(); ok {
			if rem := time.Until(dl); rem > 0 {
				perServer = rem / time.Duration(remaining)
			}
		}
		sCtx, cancel := context.WithTimeout(ctx, perServer)
		target := net.JoinHostPort(srv.String(), "53")
		conn, err := p.dialUDP(sCtx, target)
		if err != nil {
			cancel()
			lastErr = err
			continue
		}
		if dl, ok := sCtx.Deadline(); ok {
			_ = conn.SetDeadline(dl)
		}
		if _, err := conn.Write(raw); err != nil {
			_ = conn.Close()
			cancel()
			lastErr = err
			continue
		}
		buf := make([]byte, maxDNSWireSize)
		n, err := conn.Read(buf)
		_ = conn.Close()
		cancel()
		if err != nil {
			lastErr = err
			continue
		}
		return buf[:n], nil
	}
	return nil, lastErr
}

func (p *dnsProxy) resolveHost(ctx context.Context, raw []byte) ([]byte, error) {
	var parser dnsmessage.Parser
	hdr, err := parser.Start(raw)
	if err != nil {
		return nil, err
	}
	q, err := parser.Question()
	if err != nil {
		return buildDNSError(hdr, dnsmessage.Question{}, dnsmessage.RCodeFormatError)
	}

	name := strings.TrimSuffix(q.Name.String(), ".")
	b := dnsmessage.NewBuilder(make([]byte, 0, 512), dnsmessage.Header{
		ID:                 hdr.ID,
		Response:           true,
		RecursionDesired:   hdr.RecursionDesired,
		RecursionAvailable: true,
		RCode:              dnsmessage.RCodeSuccess,
	})
	b.EnableCompression()
	if err := b.StartQuestions(); err != nil {
		return nil, err
	}
	if err := b.Question(q); err != nil {
		return nil, err
	}
	if err := b.StartAnswers(); err != nil {
		return nil, err
	}

	rcode, err := p.appendHostAnswers(ctx, &b, q, name)
	if err != nil {
		return buildDNSError(hdr, q, rcode)
	}
	return b.Finish()
}

func (p *dnsProxy) appendHostAnswers(ctx context.Context, b *dnsmessage.Builder, q dnsmessage.Question, name string) (dnsmessage.RCode, error) {
	resHdr := dnsmessage.ResourceHeader{
		Name:  q.Name,
		Type:  q.Type,
		Class: dnsmessage.ClassINET,
		TTL:   dnsDefaultTTL,
	}
	switch q.Type {
	case dnsmessage.TypeA:
		ips, err := p.resolver.LookupNetIP(ctx, "ip4", name)
		if err != nil {
			return mapDNSError(err), err
		}
		for _, ip := range ips {
			if ip4 := ip.Unmap(); ip4.Is4() {
				if err := b.AResource(resHdr, dnsmessage.AResource{A: ip4.As4()}); err != nil {
					return dnsmessage.RCodeServerFailure, err
				}
			}
		}
	case dnsmessage.TypeAAAA:
		// fastnat is IPv4-only; return empty NOERROR so resolvers never treat
		// A-only domains as NXDOMAIN.
		return dnsmessage.RCodeSuccess, nil
	case dnsmessage.TypeCNAME:
		cname, err := p.resolver.LookupCNAME(ctx, name)
		if err != nil {
			return mapDNSError(err), err
		}
		target, err := dnsmessage.NewName(ensureTrailingDot(cname))
		if err != nil {
			return dnsmessage.RCodeServerFailure, err
		}
		if err := b.CNAMEResource(resHdr, dnsmessage.CNAMEResource{CNAME: target}); err != nil {
			return dnsmessage.RCodeServerFailure, err
		}
	case dnsmessage.TypeTXT:
		txts, err := p.resolver.LookupTXT(ctx, name)
		if err != nil {
			return mapDNSError(err), err
		}
		for _, txt := range txts {
			if err := b.TXTResource(resHdr, dnsmessage.TXTResource{TXT: splitTXTChunks(txt)}); err != nil {
				return dnsmessage.RCodeServerFailure, err
			}
		}
	case dnsmessage.TypeMX:
		mxs, err := p.resolver.LookupMX(ctx, name)
		if err != nil {
			return mapDNSError(err), err
		}
		for _, mx := range mxs {
			target, err := dnsmessage.NewName(ensureTrailingDot(mx.Host))
			if err != nil {
				continue
			}
			if err := b.MXResource(resHdr, dnsmessage.MXResource{Pref: mx.Pref, MX: target}); err != nil {
				return dnsmessage.RCodeServerFailure, err
			}
		}
	default:
		// Return empty NOERROR answer for unsupported RR types (e.g. HTTPS/SVCB)
		// so macOS mDNSResponder falls back immediately to A/AAAA.
	}
	return dnsmessage.RCodeSuccess, nil
}

func mapDNSError(err error) dnsmessage.RCode {
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) && dnsErr.IsNotFound {
		return dnsmessage.RCodeNameError
	}
	return dnsmessage.RCodeServerFailure
}

func buildDNSError(hdr dnsmessage.Header, q dnsmessage.Question, rcode dnsmessage.RCode) ([]byte, error) {
	b := dnsmessage.NewBuilder(make([]byte, 0, 128), dnsmessage.Header{
		ID:                 hdr.ID,
		Response:           true,
		RecursionDesired:   hdr.RecursionDesired,
		RecursionAvailable: true,
		RCode:              rcode,
	})
	if q.Name.Length > 0 {
		if err := b.StartQuestions(); err != nil {
			return nil, err
		}
		if err := b.Question(q); err != nil {
			return nil, err
		}
	}
	return b.Finish()
}

func ensureTrailingDot(s string) string {
	if strings.HasSuffix(s, ".") {
		return s
	}
	return s + "."
}

func splitTXTChunks(s string) []string {
	if len(s) <= 255 {
		return []string{s}
	}
	chunks := make([]string, 0, (len(s)+254)/255)
	for len(s) > 255 {
		chunks = append(chunks, s[:255])
		s = s[255:]
	}
	if len(s) > 0 {
		chunks = append(chunks, s)
	}
	return chunks
}
