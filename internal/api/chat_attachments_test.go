package api

import (
	"encoding/base64"
	"strings"
	"testing"
)

func TestParseAttachmentsDecodesBase64AndStripsDataURLPrefix(t *testing.T) {
	png := []byte{0x89, 'P', 'N', 'G'}
	raw := "data:image/png;base64," + base64.StdEncoding.EncodeToString(png)

	inputs, err := parseAttachments([]attachmentPayload{{
		Kind:       "image",
		Filename:   "grafana.png",
		MediaType:  "image/png",
		DataBase64: raw,
	}})
	if err != nil {
		t.Fatalf("parseAttachments returned error: %v", err)
	}
	if len(inputs) != 1 {
		t.Fatalf("expected 1 input, got %d", len(inputs))
	}
	if string(inputs[0].Data) != string(png) {
		t.Fatal("base64 payload was not decoded correctly")
	}
	if inputs[0].Kind != "image" {
		t.Fatalf("unexpected kind: %q", inputs[0].Kind)
	}
}

func TestParseAttachmentsDefaultsKindToImage(t *testing.T) {
	inputs, err := parseAttachments([]attachmentPayload{{
		DataBase64: base64.StdEncoding.EncodeToString([]byte("x")),
	}})
	if err != nil {
		t.Fatalf("parseAttachments returned error: %v", err)
	}
	if inputs[0].Kind != "image" {
		t.Fatalf("empty kind should default to image, got %q", inputs[0].Kind)
	}
}

func TestParseAttachmentsRequiresImagePayload(t *testing.T) {
	_, err := parseAttachments([]attachmentPayload{{Kind: "image", Filename: "empty.png"}})
	if err == nil || !strings.Contains(err.Error(), "data_base64") {
		t.Fatalf("expected a missing payload error, got %v", err)
	}
}

func TestParseAttachmentsRejectsBrokenBase64(t *testing.T) {
	_, err := parseAttachments([]attachmentPayload{{Kind: "image", DataBase64: "!!!!"}})
	if err == nil {
		t.Fatal("expected an invalid base64 error")
	}
}

func TestParseAttachmentsKeepsLinkURL(t *testing.T) {
	inputs, err := parseAttachments([]attachmentPayload{{
		Kind: "link",
		URL:  "https://grafana.internal/d/abc",
	}})
	if err != nil {
		t.Fatalf("parseAttachments returned error: %v", err)
	}
	if inputs[0].SourceURL != "https://grafana.internal/d/abc" {
		t.Fatalf("unexpected url: %q", inputs[0].SourceURL)
	}
}
