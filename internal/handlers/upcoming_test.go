package handlers

import (
	"reflect"
	"testing"
	"time"

	"github.com/dukerupert/south-hills-coc/internal/ical"
)

func TestSelectUpcoming(t *testing.T) {
	mst := time.FixedZone("MST", -7*60*60)
	now := time.Date(2027, 1, 5, 12, 0, 0, 0, mst)
	at := func(month time.Month, day, hour int) time.Time {
		return time.Date(2027, month, day, hour, 0, 0, 0, time.UTC) // as production labels them
	}
	got := selectUpcoming([]ical.Event{
		{Summary: "Men's Breakfast", Start: at(2, 6, 8)}, // later repeat
		{Summary: "Potluck", Start: at(1, 17, 0), Description: "Bring a dish #Home"},
		{Summary: "Men’s Breakfast", Start: at(1, 9, 8)},
		{Summary: "Jane Doe Recovery Group", Start: at(1, 7, 17)},            // private
		{Summary: "Already over", Start: at(1, 5, 11), Description: "#home"}, // past
		{Summary: "Starts soon", Start: at(1, 5, 13), Description: "#home"},  // today, still ahead
		{Summary: "Too far out", Start: at(3, 20, 9), Description: "#home"},  // beyond window
	}, now)
	want := []UpcomingEvent{
		{"Starts soon", "Tuesday, January 5", "1:00 PM"},
		{"Men’s Breakfast", "Saturday, January 9", "8:00 AM"},
		{"Potluck", "Sunday, January 17", ""},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %v\nwant %v", got, want)
	}
}

func TestNextSunday(t *testing.T) {
	for day, want := range map[int]int{2: 3, 3: 3, 4: 10} { // Sat, Sun, Mon
		if got := nextSunday(time.Date(2027, 1, day, 9, 0, 0, 0, time.UTC)).Day(); got != want {
			t.Errorf("January %d: next Sunday = %d, want %d", day, got, want)
		}
	}
}

func TestHomeTagIsNotShownOnEventsPage(t *testing.T) {
	if got := toEventView(ical.Event{Description: "Bring a dish #home"}).Description; got != "Bring a dish" {
		t.Errorf("description = %q", got)
	}
}
