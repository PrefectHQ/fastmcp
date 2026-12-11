package otel

import (
	"testing"
)

func TestModeFromEnv(t *testing.T) {
	t.Parallel()
	tests := []struct {
		value   string
		want    Mode
		wantErr bool
	}{
		{"", ModeNative, false},
		{"native", ModeNative, false},
		{"propagation_only", ModePropagationOnly, false},
		{"off", ModeOff, false},
		{"loud", "", true},
	}
	for _, tt := range tests {
		t.Run(tt.value, func(t *testing.T) {
			t.Parallel()
			got, err := modeFromEnv(func(string) string { return tt.value })
			if got != tt.want || (err != nil) != tt.wantErr {
				t.Errorf("modeFromEnv(%q) = %q, %v; want %q, error %t", tt.value, got, err, tt.want, tt.wantErr)
			}
		})
	}
}
