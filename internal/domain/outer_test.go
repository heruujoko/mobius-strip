package domain

import "testing"

func TestGradeValid(t *testing.T) {
	for _, tt := range []struct {
		grade Grade
		valid bool
	}{{"", false}, {"P0", true}, {"P1", true}, {"P2", true}, {"P3", true}, {"P4", false}, {"p1", false}} {
		if got := tt.grade.Valid(); got != tt.valid {
			t.Errorf("Grade(%q).Valid() = %v", tt.grade, got)
		}
	}
}

func TestProjectModeValid(t *testing.T) {
	for _, tt := range []struct {
		mode  ProjectMode
		valid bool
	}{
		{"", false},
		{ProjectModeInherit, true},
		{ProjectModeIngestOnly, true},
		{ProjectModeFreeze, true},
		{"INHERIT", false},
		{"paused", false},
	} {
		if got := tt.mode.Valid(); got != tt.valid {
			t.Errorf("ProjectMode(%q).Valid() = %v, want %v", tt.mode, got, tt.valid)
		}
	}
}
