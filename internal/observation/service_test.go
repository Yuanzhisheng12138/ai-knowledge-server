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
