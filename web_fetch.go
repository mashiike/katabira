package katabira

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"golang.org/x/net/html"
)

const (
	webFetchLimit        = 256 << 10
	webFetchMaxRedirects = 10
)

func validateWebURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil {
		return fmt.Errorf("WebFetch requires a public HTTP or HTTPS URL")
	}
	if strings.EqualFold(u.Hostname(), "localhost") || strings.HasSuffix(strings.ToLower(u.Hostname()), ".localhost") {
		return fmt.Errorf("WebFetch does not allow local addresses")
	}
	if ip, err := netip.ParseAddr(u.Hostname()); err == nil && !publicIP(ip) {
		return fmt.Errorf("WebFetch does not allow local addresses")
	}
	return nil
}

// globalUnicastPrivatePrefixes are global unicast ranges that still reach private
// networks: shared address space (RFC 6598, used by carrier-grade NAT and
// some cloud metadata services), benchmarking (RFC 2544), NAT64 (RFC 6052),
// 6to4 (RFC 3056), and IPv4-compatible IPv6 addresses.
var globalUnicastPrivatePrefixes = []netip.Prefix{
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("::/96"),
}

func publicIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLinkLocalUnicast() {
		return false
	}
	for _, prefix := range globalUnicastPrivatePrefixes {
		if prefix.Contains(ip) {
			return false
		}
	}
	return true
}

func fetchWeb(ctx context.Context, rawURL string) (webResult, error) {
	transport := &http.Transport{
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(address)
			if err != nil {
				return nil, err
			}
			addresses, err := net.DefaultResolver.LookupIPAddr(ctx, host)
			if err != nil {
				return nil, err
			}
			for _, address := range addresses {
				ip, ok := netip.AddrFromSlice(address.IP)
				if !ok || !publicIP(ip) {
					return nil, fmt.Errorf("WebFetch does not allow local addresses")
				}
			}
			if len(addresses) == 0 {
				return nil, fmt.Errorf("WebFetch could not resolve %q", host)
			}
			var dialer net.Dialer
			return dialer.DialContext(ctx, network, net.JoinHostPort(addresses[0].IP.String(), port))
		},
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{
		Timeout:   20 * time.Second,
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= webFetchMaxRedirects {
				return fmt.Errorf("WebFetch stopped after %d redirects", webFetchMaxRedirects)
			}
			return validateWebURL(req.URL.String())
		},
	}
	return fetchWebWithClient(ctx, rawURL, client)
}

func fetchWebWithClient(ctx context.Context, rawURL string, client *http.Client) (webResult, error) {
	if err := validateWebURL(rawURL); err != nil {
		return webResult{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return webResult{}, err
	}
	req.Header.Set("Accept", "text/html, text/plain;q=0.9")
	resp, err := client.Do(req)
	if err != nil {
		return webResult{}, err
	}
	defer func() {
		if err := resp.Body.Close(); err != nil {
			slog.Warn("close WebFetch response", "url", rawURL, "error", err)
		}
	}()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return webResult{}, fmt.Errorf("WebFetch HTTP %d for %s", resp.StatusCode, rawURL)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, webFetchLimit+1))
	if err != nil {
		return webResult{}, err
	}
	if len(data) > webFetchLimit {
		return webResult{}, fmt.Errorf("WebFetch response exceeds %d bytes", webFetchLimit)
	}
	mediaType, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	result := webResult{Sources: []webSource{{URL: resp.Request.URL.String()}}}
	switch mediaType {
	case "", "text/plain":
		result.Content = string(data)
	case "text/html":
		root, err := html.Parse(strings.NewReader(string(data)))
		if err != nil {
			return webResult{}, err
		}
		result.Content, result.Sources[0].Title = htmlText(root)
	default:
		return webResult{}, fmt.Errorf("WebFetch does not support content type %q", mediaType)
	}
	return result, nil
}

func htmlText(root *html.Node) (string, string) {
	var out strings.Builder
	var title string
	var walk func(*html.Node, bool, bool)
	walk = func(node *html.Node, skip, inTitle bool) {
		if node.Type == html.ElementNode {
			skip = skip || node.Data == "script" || node.Data == "style" || node.Data == "noscript"
			inTitle = inTitle || node.Data == "title"
			if node.Data == "p" || node.Data == "div" || node.Data == "h1" || node.Data == "h2" || node.Data == "li" || node.Data == "br" {
				out.WriteByte('\n')
			}
		}
		if node.Type == html.TextNode && !skip {
			text := strings.TrimSpace(node.Data)
			if text != "" {
				if inTitle {
					title += text
				} else {
					out.WriteString(text)
					out.WriteByte(' ')
				}
			}
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			walk(child, skip, inTitle)
		}
	}
	walk(root, false, false)
	return strings.TrimSpace(out.String()), title
}
