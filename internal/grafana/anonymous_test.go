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
			fmt.Fprintf(w, `{"results":{"%s":{"status":200,"frames":[{"schema":{"fields":[{"name":"power","type":"number"}]},"data":{"values":[[4,8]]}}]}}}`, query.Queries[0].RefID)
		default:
			t.Errorf("unexpected request to %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer upstream.Close()

	cfg := config.GrafanaConfig{Token: "private-deployment-token", TimeoutSeconds: 3}
	panels := New(cfg).WithAnonymousTransport()
	// Use the test server as the upstream. The production dial policy is
	// exercised separately for protected and publicly routable addresses.
	panels.client.Transport.(*http.Transport).DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		if address != "grafana.example.com:80" {
			t.Errorf("unexpected upstream address: %s", address)
		}
		return (&net.Dialer{}).DialContext(ctx, network, upstream.Listener.Addr().String())
	}
	client := (*MCPClient)(nil).WithAnonymousClient(panels)
	kb := uuid.New()
	template := MCPTarget{KnowledgeID: kb, URL: "https://old-grafana.example/d/pcs/site?orgId=1&viewPanel=242"}
	pasted := pastedOrigin + "/d/pcs/other-site?orgId=1&var-deviceId=pcs-7"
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
	evidence, source, queries, err := client.PanelEvidence(context.Background(), resolved, time.Hour)
	if err != nil || len(queries) != 1 || queries[0].Status != "ok" ||
		len(evidence.Table) != 1 || evidence.Table[0]["最后值"] != "8" || !strings.HasPrefix(source, pastedOrigin) {
		t.Fatalf("unexpected data: %+v, %+v, %s, %v", evidence, queries, source, err)
	}
	redirect, _ := client.ValidateDashboardLink(kb, pastedOrigin+"/d/redirect/other?orgId=1")
	if _, err := client.ListDashboardPanels(context.Background(), redirect); err == nil {
		t.Fatal("redirect should be rejected")
	}

}

func TestMiniDashboardMatchesOriginUIDAndOrganization(t *testing.T) {
	client := (*MCPClient)(nil).WithAnonymousClient(New(config.GrafanaConfig{}).WithAnonymousTransport())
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
	client := (*MCPClient)(nil).WithAnonymousClient(New(config.GrafanaConfig{}).WithAnonymousTransport())
	link, err := client.ValidateDashboardLink(uuid.New(), "http://localhost/d/pcs/site")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.ListDashboardPanels(context.Background(), link); !errors.Is(err, ErrDestinationNotAllowed) {
		t.Fatalf("hostname resolving to loopback must be rejected: %v", err)
	}
}
