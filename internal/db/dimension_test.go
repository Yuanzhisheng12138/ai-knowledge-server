package db

import "testing"

func TestParseVectorDimension(t *testing.T) {
	tests := []struct {
		columnType string
		want       int
	}{
		{columnType: "vector(1024)", want: 1024},
		{columnType: "vector(1536)", want: 1536},
		{columnType: "vector", want: 0},
		{columnType: "text", want: 0},
		{columnType: "", want: 0},
		{columnType: "vector(abc)", want: 0},
		{columnType: "vector(0)", want: 0},
	}
	for _, tc := range tests {
		if got := ParseVectorDimension(tc.columnType); got != tc.want {
			t.Fatalf("ParseVectorDimension(%q) = %d, want %d", tc.columnType, got, tc.want)
		}
	}
}
