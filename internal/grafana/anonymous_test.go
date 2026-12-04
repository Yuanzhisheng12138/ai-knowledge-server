package grafana

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/config"
	"github.com/google/uuid"
)

func TestAnonymousGrafanaUsesPastedAddress(t *testing.T) {
	const pastedOrigin = "http://grafana.example.com"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != "grafana.example.com" || r.Header.Get("Authorization") != "" || r.Header.Get("X-Grafana-Org-Id") != "1" {
			t.Error("anonymous request must send only the selected organization")
		}
		switch r.URL.Path {
		case "/api/dashboards/uid/pcs":
			fmt.Fprint(w, `{"dashboard":{"title":"测试看板","panels":[
				{"id":242,"title":"PCS 功率","datasource":{"type":"influxdb","uid":"ds"},"targets":[
					{"refId":"A","query":"from(bucket: \"telemetry\") |> filter(fn: (r) => r.device == \"$deviceId\")"},
					{"refId":"B","query":"from(bucket: \"telemetry\")","hide":true}
				]}
			]}}`)
		case "/api/dashboards/uid/redirect":
			http.Redirect(w, r, "/redirected", http.StatusFound)
		case "/api/ds/query":
			var query dsQueryBody
			if err := json.NewDecoder(r.Body).Decode(&query); err != nil || len(query.Queries) != 1 {
				t.Errorf("unexpected query: %+v, %v", query, err)
				w.WriteHeader(400)
				return
			}
			if !strings.Contains(query.Queries[0].Query, `device == "pcs-7"`) {
				t.Errorf("pasted variable not applied: %s", query.Queries[0].Query)
			}
			if query.From != "1767261600000" || query.To != "1767265200000" {
				t.Errorf("relative window did not use batch time: %s to %s", query.From, query.To)
			}
			fmt.Fprintf(w, `{"results":{"%s":{"status":200,"frames":[{"schema":{"fields":[{"name":"time","type":"time"},{"name":"power","type":"number"}]},"data":{"values":[[1767261600000,1767261600543,1767261601000,1767261602000],[4,6,null,8]]}}]}}}`, query.Queries[0].RefID)
		default:
			t.Errorf("unexpected request to %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer upstream.Close()

	cfg := config.GrafanaConfig{Token: "private-deployment-token", TimeoutSeconds: 3}
	panels, err := New(cfg).WithAnonymousTransport(nil)
	if err != nil {
		t.Fatal(err)
	}
	// Use the test server as the upstream. The production dial policy is
	// exercised separately for protected and publicly routable addresses.
	panels.client.Transport.(*anonymousHTTPTransport).public.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		if address != "grafana.example.com:80" {
			t.Errorf("unexpected upstream address: %s", address)
		}
		return (&net.Dialer{}).DialContext(ctx, network, upstream.Listener.Addr().String())
	}
	client := (*MCPClient)(nil).WithAnonymousClient(panels)
	kb := uuid.New()
	template := MCPTarget{KnowledgeID: kb, URL: "https://old-grafana.example/d/pcs/site?orgId=1&viewPanel=242"}
	pasted := pastedOrigin + "/d/pcs/other-site?orgId=1&from=now-1h&to=now&var-deviceId=pcs-7&var-projectName=" + url.QueryEscape("储能项目（二期）125kW/261kWh")
	resolved, err := client.ResolvePanelTarget(template, pasted)
	if err != nil || !strings.HasPrefix(resolved.URL, pastedOrigin+"/d/pcs/other-site?") {
		t.Fatalf("resolved destination %s, error %v", resolved.URL, err)
	}
	if client.MatchesContext(template, strings.Replace(pasted, "orgId=1", "orgId=2", 1), false) {
		t.Fatal("different organizations must not match")
	}
	link, err := client.ValidateDashboardLink(kb, pasted)
	if err != nil {
		t.Fatal(err)
	}
	dashboard, err := client.ListDashboardPanels(context.Background(), link)
	if err != nil || len(dashboard.Panels) != 1 || dashboard.Panels[0].QueryCount != 1 {
		t.Fatalf("unexpected panel list: %+v, %v", dashboard, err)
	}
	evidence, source, queries, err := client.PanelEvidenceAt(context.Background(), resolved, 0, time.UnixMilli(1767265200000))
	if err != nil || len(queries) != 1 || queries[0].Status != "ok" ||
		len(evidence.Table) != 1 || evidence.Table[0]["最后值"] != "8" || !strings.HasPrefix(source, pastedOrigin) {
		t.Fatalf("unexpected data: %+v, %+v, %s, %v", evidence, queries, source, err)
	}
	if len(evidence.Curves) != 1 || len(evidence.CurveFacts) != 1 || len(evidence.Curves[0].Samples) != 3 ||
		evidence.Curves[0].Samples[1].TimeMS != 1767261600543 || evidence.Curves[0].Samples[1].Value != 6 {
		t.Fatalf("expected all valid samples at the original timestamps: %+v", evidence.Curves)
	}
	redirect, _ := client.ValidateDashboardLink(kb, pastedOrigin+"/d/redirect/other?orgId=1")
	if _, err := client.ListDashboardPanels(context.Background(), redirect); err == nil {
		t.Fatal("redirect should be rejected")
	}

}

func TestMiniDashboardMatchesOriginUIDAndOrganization(t *testing.T) {
	panels, err := New(config.GrafanaConfig{}).WithAnonymousTransport(nil)
	if err != nil {
		t.Fatal(err)
	}
	client := (*MCPClient)(nil).WithAnonymousClient(panels)
	base := MCPTarget{KnowledgeID: uuid.New(), URL: "https://prod.example.com/d/pcs/template?orgId=1&viewPanel=242"}
	for _, tt := range []struct {
		name  string
		url   string
		match bool
	}{
		{"default port, case, slug and variables", "https://PROD.example.com.:443/d/pcs/other?var-deviceId=pcs-7&from=now-3h&to=now", true},
		{"same dashboard panel link", "https://prod.example.com/d/pcs/other?orgId=1&viewPanel=519", true},
		{"different instance", "https://dev.example.com/d/pcs/other?orgId=1", false},
		{"different port", "https://prod.example.com:8443/d/pcs/other?orgId=1", false},
		{"different scheme", "http://prod.example.com/d/pcs/other?orgId=1", false},
		{"different dashboard", "https://prod.example.com/d/bms/other?orgId=1", false},
		{"different organization", "https://prod.example.com/d/pcs/other?orgId=2", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := client.MatchesMiniDashboardContext(base, tt.url); got != tt.match {
				t.Fatalf("mini Dashboard match = %t, want %t", got, tt.match)
			}
		})
	}
}

func TestAnonymousGrafanaRejectsNonPublicDestinations(t *testing.T) {
	for _, raw := range []string{
		"0.0.0.0", "10.2.4.8", "100.64.1.2", "127.0.0.1", "168.63.129.16", "169.254.169.254",
		"192.168.0.2", "::1", "::ffff:127.0.0.1", "fd00::1", "fe80::1", "64:ff9b::a00:1", "2002:a00:1::1",
	} {
		t.Run(raw, func(t *testing.T) {
			if isPublicGrafanaAddress(netip.MustParseAddr(raw)) {
				t.Fatalf("protected destination allowed: %s", raw)
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			conn, err := dialPublicGrafana(ctx, "tcp", net.JoinHostPort(raw, "80"))
			if conn != nil {
				conn.Close()
			}
			if !errors.Is(err, ErrDestinationNotAllowed) {
				t.Fatalf("unexpected dial result: %v", err)
			}
		})
	}
	for _, raw := range []string{"8.8.8.8", "2606:4700::1111"} {
		if !isPublicGrafanaAddress(netip.MustParseAddr(raw)) {
			t.Errorf("public destination rejected: %s", raw)
		}
	}
	panels, err := New(config.GrafanaConfig{}).WithAnonymousTransport(nil)
	if err != nil {
		t.Fatal(err)
	}
	client := (*MCPClient)(nil).WithAnonymousClient(panels)
	link, err := client.ValidateDashboardLink(uuid.New(), "http://localhost/d/pcs/site")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.ListDashboardPanels(context.Background(), link); !errors.Is(err, ErrDestinationNotAllowed) {
		t.Fatalf("hostname resolving to loopback must be rejected: %v", err)
	}
}

func TestAnonymousPrivateRoutesRequireExactOrigin(t *testing.T) {
	client, err := New(config.GrafanaConfig{}).WithAnonymousTransport([]string{"http://grafana.example.com=192.168.1.10"})
	if err != nil {
		t.Fatal(err)
	}
	transport := client.client.Transport.(*anonymousHTTPTransport)
	private := transport.private["http://grafana.example.com:80"]
	publicDial := errors.New("public dial")
	privateDial := errors.New("private dial")
	transport.public.DialContext = func(context.Context, string, string) (net.Conn, error) { return nil, publicDial }
	private.DialContext = func(context.Context, string, string) (net.Conn, error) { return nil, privateDial }

	for _, tt := range []struct {
		url  string
		want error
	}{
		{"http://GRAFANA.example.com:80/api/health", privateDial},
		{"https://grafana.example.com:80/api/health", publicDial},
		{"http://grafana.example.com:81/api/health", publicDial},
		{"http://sub.grafana.example.com/api/health", publicDial},
		{"http://192.168.1.10/api/health", publicDial},
	} {
		if _, err := client.client.Get(tt.url); !errors.Is(err, tt.want) {
			t.Errorf("%s: got %v, want %v", tt.url, err, tt.want)
		}
	}

	for _, entry := range []string{
		"http://grafana.example.com/path=192.168.1.10",
		"http://user@grafana.example.com=192.168.1.10",
		"http://grafana.example.com=127.0.0.1",
		"http://grafana.example.com=169.254.169.254",
		"http://grafana.example.com=192.168.1.0/24",
		"http://192.168.1.10=192.168.1.10",
	} {
		if _, err := New(config.GrafanaConfig{}).WithAnonymousTransport([]string{entry}); err == nil {
			t.Errorf("invalid mapping accepted: %s", entry)
		}
	}
}

func TestMiniDashboardReusesOnlyConfiguredRegionalOrigins(t *testing.T) {
	const dev = "http://dev.grafana.example.com"
	const eu = "http://eu.grafana.example.com"
	panels, err := New(config.GrafanaConfig{}).WithAnonymousTransport([]string{
		dev + "=192.168.1.10", eu + "=192.168.1.10", "http://other.grafana.example.com=192.168.1.10",
	}, dev, eu)
	if err != nil {
		t.Fatal(err)
	}
	client := (*MCPClient)(nil).WithAnonymousClient(panels)
	template := MCPTarget{KnowledgeID: uuid.New(), URL: dev + "/d/pcs/dev?orgId=1&var-bucket=ems_cloud_dev&viewPanel=242"}
	source := eu + "/d/pcs/prod?orgId=1&var-bucket=ems_cloud&var-deviceId=pcs-2&from=now-3h"
	got, regional, err := client.ResolveMiniDashboardTarget(template, source)
	if err != nil || !regional || !strings.HasPrefix(got.URL, eu+"/d/pcs/prod?") ||
		!strings.Contains(got.URL, "var-bucket=ems_cloud&") || !strings.Contains(got.URL, "var-deviceId=pcs-2") {
		t.Fatalf("unexpected regional result: %s (%t), %v", got.URL, regional, err)
	}
	for _, raw := range []string{
		"http://other.grafana.example.com/d/pcs/prod?orgId=1",
		eu + "/d/other/prod?orgId=1", eu + "/d/pcs/prod?orgId=2",
	} {
		if client.MatchesMiniDashboardContext(template, raw) {
			t.Errorf("unexpected regional match: %s", raw)
		}
	}
}

func TestAnonymousDisplayNamePunctuationDoesNotEnterQueries(t *testing.T) {
	client, err := New(config.GrafanaConfig{}).WithAnonymousTransport(nil)
	if err != nil {
		t.Fatal(err)
	}
	const base = "https://grafana.example.com/d/pcs/board?orgId=1&viewPanel=7"
	name := url.QueryEscape("某项目（二期）125kW/261kWh")
	link, err := client.ParsePanelLink(base + "&var-projectName=" + name)
	if err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{
		"&var-bucket=" + name, "&var-deviceId=" + name, "&var-projectName=bad%22name",
	} {
		if _, err := client.ParsePanelLink(base + suffix); !errors.Is(err, errInvalidGrafanaVariables) {
			t.Fatalf("unsafe link variable: %v", err)
		}
	}
	var dashboard dashboardResponse
	dashboard.Dashboard.Panels = []panel{{
		ID: 7, Datasource: json.RawMessage(`{"type":"influxdb","uid":"test"}`),
		Targets: []target{
			{RefID: "A", Query: `from(bucket: "read") |> filter(fn: (r) => r.project == "${projectName:raw}")`},
			{RefID: "B", Query: `from(bucket: "read") |> filter(fn: (r) => r.project == "$projectName")`},
		},
	}}
	outcomes := client.runQueries(context.Background(), link, client.buildQueries(&dashboard, link, ""))
	if len(outcomes) != 2 {
		t.Fatalf("expected both blocked queries to report errors, got %d results", len(outcomes))
	}
	for _, outcome := range outcomes {
		if !strings.Contains(outcome.err, "显示名称") || outcome.plan.request.Query != "" {
			t.Fatalf("query entry was not blocked before execution: %+v", outcome)
		}
	}
}

func TestAnonymousControllerDashboardKeepsExplicitEmptySelection(t *testing.T) {
	panels, err := New(config.GrafanaConfig{}).WithAnonymousTransport(nil)
	if err != nil {
		t.Fatal(err)
	}
	client := (*MCPClient)(nil).WithAnonymousClient(panels)
	kb := uuid.New()
	const base = "https://grafana.example.com/d/controller/board?orgId=1&var-bucket=ems_cloud"
	pasted := base + "&var-groupId=group-7&var-ctrlName=&var-ctrlId="
	got, err := client.ValidateDashboardLink(kb, pasted)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"ctrlId", "ctrlName"} {
		if values := got.Vars[name]; len(values) != 1 || values[0] != "" {
			t.Fatalf("%s must retain its explicit empty selection: %#v", name, values)
		}
	}
	template, err := client.CompactDashboardURL(kb, pasted)
	if err != nil {
		t.Fatal(err)
	}
	if template != base {
		t.Fatalf("expected only dashboard and fixed bucket in saved URL, got %s", template)
	}
	target, err := PanelURLFromDashboard(template, 7)
	if err != nil {
		t.Fatal(err)
	}
	resolved, regional, err := client.ResolveMiniDashboardTarget(MCPTarget{KnowledgeID: kb, URL: target}, pasted)
	if err != nil || regional {
		t.Fatalf("resolve controller mini Dashboard: %v", err)
	}
	link, err := panels.ParsePanelLink(resolved.URL)
	if err != nil {
		t.Fatal(err)
	}
	if query := interpolate(`r.groupId == "${groupId}" and r.ctrlId == "${ctrlId}"`, link, "influxdb", time.Second); query != `r.groupId == "group-7" and r.ctrlId == ""` {
		t.Fatalf("unexpected query context: %s", query)
	}
	for _, raw := range []string{base + "&var-groupId=", pasted + "&var-ctrlId=other", base + "&var-ctrlId=bad%22id"} {
		if _, err := client.ValidateDashboardLink(kb, raw); !errors.Is(err, errInvalidGrafanaVariables) {
			t.Fatalf("expected validation to reject malformed variables, got %v", err)
		}
	}
}
