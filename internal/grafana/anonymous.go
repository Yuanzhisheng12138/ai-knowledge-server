package grafana

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

var ErrDestinationNotAllowed = errors.New("Grafana 目标地址未通过匿名取数校验")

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

type anonymousHTTPTransport struct {
	public  *http.Transport
	private map[string]*http.Transport
}

func (t *anonymousHTTPTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if transport := t.private[normalizedOrigin(req.URL.Scheme+"://"+req.URL.Host)]; transport != nil {
		return transport.RoundTrip(req)
	}
	return t.public.RoundTrip(req)
}

// WithAnonymousTransport keeps public DNS checks and adds only the exact
// private origins that the deployment pins to a single RFC 1918 IPv4 address.
func (c *Client) WithAnonymousTransport(privateOrigins []string, sharedMiniOrigins ...string) (*Client, error) {
	transport := &anonymousHTTPTransport{
		public: &http.Transport{
			DialContext:         dialPublicGrafana,
			TLSHandshakeTimeout: c.client.Timeout,
			DisableKeepAlives:   true,
		},
		private: make(map[string]*http.Transport, len(privateOrigins)),
	}
	for _, entry := range privateOrigins {
		rawOrigin, rawIP, ok := strings.Cut(entry, "=")
		origin, err := url.Parse(strings.TrimSpace(rawOrigin))
		ip, ipErr := netip.ParseAddr(strings.TrimSpace(rawIP))
		if !ok || err != nil || origin == nil || (origin.Scheme != "http" && origin.Scheme != "https") ||
			origin.Hostname() == "" || origin.User != nil || origin.RawQuery != "" || origin.ForceQuery || origin.Fragment != "" ||
			(origin.Path != "" && origin.Path != "/") || ipErr != nil || !ip.Is4() || !ip.IsPrivate() {
			return nil, errors.New("GRAFANA_ANONYMOUS_PRIVATE_ORIGINS requires HTTP(S) origin=private IPv4")
		}
		if _, err := netip.ParseAddr(origin.Hostname()); err == nil || !strings.Contains(origin.Hostname(), ".") {
			return nil, errors.New("GRAFANA_ANONYMOUS_PRIVATE_ORIGINS requires a fully qualified hostname")
		}
		if port := origin.Port(); port != "" {
			if value, err := strconv.ParseUint(port, 10, 16); err != nil || value == 0 {
				return nil, errors.New("invalid port in GRAFANA_ANONYMOUS_PRIVATE_ORIGINS")
			}
		}
		originKey := normalizedOrigin(origin.Scheme + "://" + origin.Host)
		if _, exists := transport.private[originKey]; exists {
			return nil, errors.New("duplicate origin in GRAFANA_ANONYMOUS_PRIVATE_ORIGINS")
		}
		transport.private[originKey] = &http.Transport{
			DisableKeepAlives:   true,
			TLSHandshakeTimeout: c.client.Timeout,
			DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
				_, port, err := net.SplitHostPort(address)
				if err != nil {
					return nil, err
				}
				// Dial the configured IP directly and keep the URL host for HTTP and TLS.
				return (&net.Dialer{}).DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
			},
		}
	}

	shared := make(map[string]bool, len(sharedMiniOrigins))
	for _, entry := range sharedMiniOrigins {
		origin, err := url.Parse(strings.TrimSpace(entry))
		if err != nil || origin.Hostname() == "" || origin.User != nil || origin.RawQuery != "" ||
			origin.ForceQuery || origin.Fragment != "" || (origin.Path != "" && origin.Path != "/") {
			return nil, errors.New("GRAFANA_MINI_DASHBOARD_SHARED_ORIGINS requires exact configured Grafana origins")
		}
		key := normalizedOrigin(origin.Scheme + "://" + origin.Host)
		if transport.private[key] == nil {
			return nil, errors.New("GRAFANA_MINI_DASHBOARD_SHARED_ORIGINS must reference configured Grafana private origins")
		}
		shared[key] = true
	}

	out := *c
	out.anonymous = true
	out.sharedMiniOrigins = shared
	out.hosts, out.tokenHosts, out.token = nil, nil, ""
	out.client = &http.Client{
		Transport: transport,
		Timeout:   c.client.Timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	return &out, nil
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

var (
	errInvalidGrafanaVariables = errors.New("Grafana 链接的变量格式无效")
	anonymousDisplayName       = regexp.MustCompile(`^[\p{L}\p{N} _.#:@()/（）·、，％%+＋-]{1,256}$`)
)

func validateAnonymousVariables(link *PanelLink, allowDisplayNames bool) error {
	if len(link.Vars) > 32 {
		return fmt.Errorf("%w：最多支持 32 个变量", errInvalidGrafanaVariables)
	}
	for name, values := range link.Vars {
		if !anonymousVariableName.MatchString(name) || len(values) != 1 {
			return fmt.Errorf("%w：var-%q 需要有效变量名和单个值", errInvalidGrafanaVariables, name)
		}
		if values[0] == "" {
			// The controller dashboard explicitly leaves these two values blank
			// when the URL represents a group rather than a selected controller.
			if name == "ctrlName" || name == "ctrlId" {
				continue
			}
			return fmt.Errorf("%w：var-%s 不能为空", errInvalidGrafanaVariables, name)
		}
		if anonymousVariable.MatchString(values[0]) {
			continue
		}
		if allowDisplayNames && (name == "projectName" || name == "deviceName") && anonymousDisplayName.MatchString(values[0]) {
			continue
		}
		return fmt.Errorf("%w：var-%s 包含不支持的字符或长度超限", errInvalidGrafanaVariables, name)
	}
	return nil
}

// Display names can carry punctuation in a link, but only values from the
// original query-safe character set may enter a datasource statement.
func anonymousDisplayNameQueryError(statement string, link *PanelLink) string {
	for _, name := range []string{"projectName", "deviceName"} {
		if value := link.Var(name); value != "" && !anonymousVariable.MatchString(value) &&
			(strings.Contains(statement, "${"+name+"}") || strings.Contains(statement, "${"+name+":") ||
				replaceBareVar(statement, name, "") != statement) {
			return "此查询引用了带特殊标点的显示名称，请改用项目或设备 ID 作为查询条件"
		}
	}
	return ""
}

func validAnonymousOrganization(org string) bool {
	if org == "" {
		return true
	}
	number, err := strconv.ParseUint(org, 10, 32)
	return err == nil && number > 0
}
