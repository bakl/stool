// Package probe resolves domains/IPs and checks TLS certificate validity.
package probe

import (
	"context"
	"crypto/tls"
	"net"
	"time"
)

const dialTimeout = 5 * time.Second

// ResolveResult is the outcome of a DNS lookup.
type ResolveResult struct {
	Host string
	IP   string
	Err  error
}

// Resolve looks up the first IP address for host (a domain name or literal IP).
func Resolve(host string) ResolveResult {
	if ip := net.ParseIP(host); ip != nil {
		return ResolveResult{Host: host, IP: ip.String()}
	}
	ctx, cancel := context.WithTimeout(context.Background(), dialTimeout)
	defer cancel()
	ips, err := net.DefaultResolver.LookupHost(ctx, host)
	if err != nil {
		return ResolveResult{Host: host, Err: err}
	}
	if len(ips) == 0 {
		return ResolveResult{Host: host}
	}
	return ResolveResult{Host: host, IP: ips[0]}
}

// TLSResult is the outcome of a TLS certificate check on port 443.
type TLSResult struct {
	Host   string
	Valid  bool
	Expiry time.Time
	Err    error
}

// CheckTLS dials host:443 and inspects the leaf certificate's validity window.
func CheckTLS(host string) TLSResult {
	dialer := &net.Dialer{Timeout: dialTimeout}
	conn, err := tls.DialWithDialer(dialer, "tcp", net.JoinHostPort(host, "443"), &tls.Config{
		ServerName: host,
	})
	if err != nil {
		return TLSResult{Host: host, Err: err}
	}
	defer conn.Close()

	certs := conn.ConnectionState().PeerCertificates
	if len(certs) == 0 {
		return TLSResult{Host: host, Err: err}
	}
	leaf := certs[0]
	now := time.Now()
	valid := now.After(leaf.NotBefore) && now.Before(leaf.NotAfter)
	return TLSResult{Host: host, Valid: valid, Expiry: leaf.NotAfter}
}
