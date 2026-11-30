package chat

import (
	"encoding/json"
	"testing"
)

func TestPagePtr(t *testing.T) {
	if got := pagePtr(0); got != nil {
		t.Fatalf("pagePtr(0) = %v, want nil", *got)
	}
	got := pagePtr(3)
	if got == nil || *got != 3 {
		t.Fatalf("pagePtr(3) = %v, want 3", got)
	}
}

func TestPageValue(t *testing.T) {
	if got := pageValue(nil); got != 0 {
		t.Fatalf("pageValue(nil) = %d, want 0", got)
	}
	zero := 0
	if got := pageValue(&zero); got != 0 {
		t.Fatalf("pageValue(0) = %d, want 0", got)
	}
	three := 3
	if got := pageValue(&three); got != 3 {
		t.Fatalf("pageValue(3) = %d, want 3", got)
	}
}

func TestCitationPageJSONIsNullWhenUnknown(t *testing.T) {
	payload, err := json.Marshal(Citation{})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(payload, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	page, ok := decoded["page"]
	if !ok {
		t.Fatal("page field missing")
	}
	if page != nil {
		t.Fatalf("page = %v, want null", page)
	}
}
