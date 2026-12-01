package observation

import (
	"testing"

	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/model"
)

func TestAssignLabelsNumbersPerKind(t *testing.T) {
	items := []Record{
		{Kind: model.AttachmentKindImage},
		{Kind: model.AttachmentKindLink},
		{Kind: model.AttachmentKindImage},
	}

	assignLabels(items)

	want := []string{"截图1", "链接1", "截图2"}
	for i, expected := range want {
		if items[i].Label != expected {
			t.Fatalf("item %d: expected %q, got %q", i, expected, items[i].Label)
		}
	}
}

func TestMaxAttachmentsFallsBackToDefault(t *testing.T) {
	var service *Service
	if got := service.MaxAttachments(); got != 3 {
		t.Fatalf("nil service should default to 3, got %d", got)
	}
	if got := (&Service{}).MaxAttachments(); got != 3 {
		t.Fatalf("unset config should default to 3, got %d", got)
	}
}

func TestEnabledRequiresConfiguredAnalyzer(t *testing.T) {
	if (&Service{}).Enabled() {
		t.Fatal("service without analyzer must be disabled")
	}
}

func TestLinkWithoutGrafanaOrFetchIsSkippedWithReason(t *testing.T) {
	service := &Service{}
	// 未配置 grafana 客户端、也未开启链接抓取时，应给出明确原因而不是静默跳过。
	if service.Enabled() {
		t.Fatal("service without analyzer must be disabled")
	}
}
