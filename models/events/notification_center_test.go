package events

import (
	"encoding/json"
	"reflect"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestNotificationCenterNilEvent(t *testing.T) {
	var event *Event
	if !event.ShouldShowInNotificationCenter() {
		t.Fatal("a nil event should default to eligible")
	}
}

func TestNotificationCenterEligibility(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&Event{}); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name     string
		event    *Event
		wire     string
		eligible bool
	}{
		{"omitted", NewEvent().Build(), "", true},
		{"suppressed", NewEvent().WithShowInNotificationCenter(false).Build(), "false", false},
		{"visible", NewEvent().WithShowInNotificationCenter(true).Build(), "true", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data, err := json.Marshal(tc.event)
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(data, &fields); err != nil {
				t.Fatal(err)
			}
			if got := string(fields["showInNotificationCenter"]); got != tc.wire {
				t.Fatalf("showInNotificationCenter = %q, want %q", got, tc.wire)
			}
			var decoded, stored Event
			if err := json.Unmarshal(data, &decoded); err != nil {
				t.Fatal(err)
			}
			if err := db.Create(tc.event).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.First(&stored, "id = ?", tc.event.ID).Error; err != nil {
				t.Fatal(err)
			}
			for source, got := range map[string]*Event{"JSON": &decoded, "database": &stored} {
				if !reflect.DeepEqual(got.ShowInNotificationCenter, tc.event.ShowInNotificationCenter) {
					t.Errorf("%s lost notification preference", source)
				}
				if got.ShouldShowInNotificationCenter() != tc.eligible {
					t.Errorf("%s eligibility, want %t", source, tc.eligible)
				}
			}
		})
	}
	var count int64
	if err := db.Model(&Event{}).Where("show_in_notification_center IS NOT FALSE").Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 2 {
		t.Errorf("eligible rows = %d, want 2", count)
	}
}

func TestNotificationCenterBuilderIsolation(t *testing.T) {
	builder := NewEvent().WithShowInNotificationCenter(false)
	first := builder.Build()
	second := builder.Build()
	*first.ShowInNotificationCenter = true
	if second.ShouldShowInNotificationCenter() || builder.Build().ShouldShowInNotificationCenter() {
		t.Fatal("changing a built event changed another event or its builder")
	}
}
