package grafana

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strconv"
)

var ErrDestinationNotAllowed = errors.New("Grafana 匿名取数仅支持公网地址")

var publicIPv6 = netip.MustParsePrefix("2000::/3")

var nonPublicGrafanaNetworks = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("168.63.129.16/32"), // Azure platform endpoint
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("2001::/23"), // IETF protocol assignments, including Teredo
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"), // 6to4 can embed a private IPv4 address
	netip.MustParsePrefix("3fff::/20"),
}

// WithAnonymousTransport resolves and checks each destination as it is dialed.
// Leaving the URL intact preserves the original host for HTTP and TLS.
func (c *Client) WithAnonymousTransport() *Client {
	out := *c
	out.anonymous = true
	out.hosts, out.tokenHosts, out.token = nil, nil, ""
	out.client = &http.Client{
		Transport: &http.Transport{
			DialContext:         dialPublicGrafana,
			TLSHandshakeTimeout: c.client.Timeout,
			DisableKeepAlives:   true,
		},
		Timeout: c.client.Timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	return &out
}

func (c *Client) UsesAnonymousTransport() bool {
	return c != nil && c.anonymous
}

func isPublicGrafanaAddress(addr netip.Addr) bool {
	addr = addr.Unmap()
	if addr.Zone() != "" || !addr.IsGlobalUnicast() || addr.IsPrivate() || (addr.Is6() && !publicIPv6.Contains(addr)) {
		return false
	}
	for _, prefix := range nonPublicGrafanaNetworks {
		if prefix.Contains(addr) {
			return false
		}
	}
	return true
}

func dialPublicGrafana(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}

	var addresses []netip.Addr
	if addr, err := netip.ParseAddr(host); err == nil {
		addresses = []netip.Addr{addr}
	} else {
		addresses, err = net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		if err != nil {
			return nil, fmt.Errorf("解析 Grafana 域名失败：%w", err)
		}
	}

	dialer := net.Dialer{}
	var dialErr error
	for _, addr := range addresses {
		if !isPublicGrafanaAddress(addr) {
			continue
		}
		conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(addr.Unmap().String(), port))
		if err == nil {
			return conn, nil
		}
		dialErr = err
	}
	if dialErr != nil {
		return nil, dialErr
	}
	return nil, ErrDestinationNotAllowed
}

func validAnonymousVariables(link *PanelLink) bool {
	if len(link.Vars) > 32 {
		return false
	}
	for name, values := range link.Vars {
		if !anonymousVariableName.MatchString(name) || len(values) != 1 || !anonymousVariable.MatchString(values[0]) {
			return false
		}
	}
	return true
}

func validAnonymousOrganization(org string) bool {
	if org == "" {
		return true
	}
	number, err := strconv.ParseUint(org, 10, 32)
	return err == nil && number > 0
}
