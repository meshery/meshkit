package oci

import (
	stderrors "errors"
	"strings"
	"testing"

	meshkiterrors "github.com/meshery/meshkit/errors"
)

func TestOCIErrorsKeepUnderlyingCause(t *testing.T) {
	tests := []struct {
		name      string
		build     func(error) error
		wantCode  string
		wantDesc  string
		wantLDesc string
	}{
		{
			name:      "ErrSavingImage",
			build:     ErrSavingImage,
			wantCode:  ErrSavingImageCode,
			wantDesc:  "Failed to save image",
			wantLDesc: "An error occurred while saving the image: open demo.tar: permission denied",
		},
		{
			name:      "ErrCreateLayer",
			build:     ErrCreateLayer,
			wantCode:  ErrCreateLayerCode,
			wantDesc:  "Failed to create layer",
			wantLDesc: "An error occurred while creating the layer for the image: open demo.tar: permission denied",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.build(stderrors.New("open demo.tar: permission denied"))

			if got := meshkiterrors.GetCode(err); got != tt.wantCode {
				t.Errorf("code = %q, want %q", got, tt.wantCode)
			}
			if got := meshkiterrors.GetSeverity(err); got != meshkiterrors.Alert {
				t.Errorf("severity = %v, want %v", got, meshkiterrors.Alert)
			}
			if got := meshkiterrors.GetSDescription(err); got != tt.wantDesc {
				t.Errorf("short description = %q, want %q", got, tt.wantDesc)
			}

			if got := meshkiterrors.GetLDescription(err); got != tt.wantLDesc {
				t.Errorf("long description = %q, want %q", got, tt.wantLDesc)
			}

			msg := err.Error()
			if !strings.Contains(msg, "permission denied") {
				t.Errorf("Error() does not include the underlying cause: %q", msg)
			}
			if strings.Contains(msg, "..") {
				t.Errorf("Error() contains a doubled period: %q", msg)
			}
			if strings.Contains(msg, ", ,") {
				t.Errorf("Error() contains a doubled comma: %q", msg)
			}
		})

		t.Run(tt.name+"/nil cause", func(t *testing.T) {
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("%s(nil) panicked: %v", tt.name, r)
				}
			}()
			if got := meshkiterrors.GetCode(tt.build(nil)); got != tt.wantCode {
				t.Errorf("code = %q, want %q", got, tt.wantCode)
			}
		})
	}
}
