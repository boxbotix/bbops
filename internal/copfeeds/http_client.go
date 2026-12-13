// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

package copfeeds

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

// ErrHTTPNotFound signals an upstream HTTP 404 response on an optional sub-resource.
var ErrHTTPNotFound = errors.New("copfeeds: upstream resource not found")

// NewGuardedHTTPClient builds a clean-room HTTP client enforcing loopback-default
// SSRF allowlisting, unconditional blocking of unspecified/multicast/link-local
// addresses, disabled proxy resolution, and refusal of HTTP redirects.
func NewGuardedHTTPClient(allowedHosts []string, timeout time.Duration) *http.Client {
	if timeout <= 0 {
		timeout = DefaultHTTPTimeout
	}
	normalizedAllowed := normalizeAllowedHosts(allowedHosts)
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	transport := &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			hostStr, portStr, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, fmt.Errorf("copfeeds: invalid upstream host:port: %w", err)
			}
			lowerHost := strings.ToLower(strings.TrimSpace(hostStr))
			var ips []netip.Addr
			if literalIP, parseErr := netip.ParseAddr(lowerHost); parseErr == nil {
				ips = []netip.Addr{literalIP}
			} else {
				var lookupErr error
				ips, lookupErr = net.DefaultResolver.LookupNetIP(ctx, "ip", lowerHost)
				if lookupErr != nil || len(ips) == 0 {
					return nil, fmt.Errorf("copfeeds: resolve upstream host %q: %w", lowerHost, lookupErr)
				}
			}

			explicitlyAllowed := isHostExplicitlyAllowed(lowerHost, normalizedAllowed)
			for _, ip := range ips {
				unmapped := ip.Unmap()
				if isBlockedAddress(unmapped) {
					return nil, fmt.Errorf("copfeeds: blocked upstream address %s", unmapped)
				}
				if !unmapped.IsLoopback() && !explicitlyAllowed && !isHostExplicitlyAllowed(unmapped.String(), normalizedAllowed) {
					return nil, fmt.Errorf("copfeeds: blocked non-loopback upstream address %s for host %q", unmapped, lowerHost)
				}
			}
			targetAddr := net.JoinHostPort(ips[0].Unmap().String(), portStr)
			return dialer.DialContext(ctx, network, targetAddr)
		},
	}
	return &http.Client{
		Transport: transport,
		Timeout:   timeout,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func fetchBoundedJSON(
	ctx context.Context,
	client *http.Client,
	reqURL string,
	headers map[string]string,
	accept string,
	maxBytes int64,
) ([]byte, error) {
	scrubbed := ScrubURI(reqURL)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, fmt.Errorf("copfeeds: build request %s: invalid request", scrubbed)
	}
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("copfeeds: fetch %s failed: %w", scrubbed, sanitizeTransportError(err))
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("%w: %s", ErrHTTPNotFound, scrubbed)
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return nil, fmt.Errorf("copfeeds: upstream redirect (%d) refused for %s", resp.StatusCode, scrubbed)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("copfeeds: upstream status %d for %s", resp.StatusCode, scrubbed)
	}
	if resp.ContentLength > maxBytes {
		return nil, fmt.Errorf("copfeeds: upstream body exceeds %d byte cap for %s", maxBytes, scrubbed)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("copfeeds: read body for %s failed: %w", scrubbed, sanitizeTransportError(err))
	}
	if int64(len(body)) > maxBytes {
		return nil, fmt.Errorf("copfeeds: upstream body exceeds %d byte cap for %s", maxBytes, scrubbed)
	}
	return body, nil
}

// sanitizeTransportError extracts safe diagnostic categories from transport
// errors while discarding *url.Error.URL so raw request paths, userinfo, query
// parameters, and fragments can never leak into returned errors or logs.
func sanitizeTransportError(err error) error {
	if err == nil {
		return nil
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		err = urlErr.Err
	}
	if err == nil {
		return errors.New("upstream transport error")
	}
	if errors.Is(err, context.Canceled) {
		return errors.New("request canceled")
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return errors.New("request timed out")
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return errors.New("upstream network timeout")
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return errors.New("upstream DNS lookup failed")
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) {
		return fmt.Errorf("upstream %s error", opErr.Op)
	}
	msg := err.Error()
	if strings.HasPrefix(msg, "copfeeds: blocked ") {
		return errors.New(msg)
	}
	return errors.New("upstream transport error")
}
