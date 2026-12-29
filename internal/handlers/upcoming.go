package handlers

import (
	"context"
	"log/slog"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/dukerupert/south-hills-coc/internal/ical"
)

// The church calendar is a building-use calendar: it carries private meetings
// and people's names. Nothing on it reaches the home page unless it is listed
// here or the office puts #home in the event's description.
var homeTagPattern = regexp.MustCompile(`(?i)#home\b`)

var homeEvents = []string{"Men's Breakfast"}

const (
	upcomingWindow = 35 * 24 * time.Hour
	upcomingLimit  = 4
	upcomingTTL    = 5 * time.Minute
	upcomingRetry  = 30 * time.Second // after a failed fetch
)

// UpcomingEvent is one line of the home page's "Coming up" list.
type UpcomingEvent struct {
	Summary string
	Date    string // "Saturday, January 9"
	Time    string // "8:00 AM", empty for an all-day event
}

// upcomingCache holds the last calendar fetch for the home page. The page
// never waits on the feed: it shows what is here and refreshes in the
// background, so a slow or broken calendar cannot slow the front door.
type upcomingCache struct {
	mu     sync.Mutex
	events []ical.Event
	next   time.Time // when to fetch again
	busy   bool
}

// upcoming returns the events to show now, starting a refresh if they are stale.
func (h *Handler) upcoming(now time.Time) []UpcomingEvent {
	if h.icalService == nil {
		return nil
	}
	c := &h.upcomingEvents
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.busy && time.Now().After(c.next) {
		c.busy = true
		go h.refreshUpcoming(now)
	}
	return selectUpcoming(c.events, now)
}

func (h *Handler) refreshUpcoming(now time.Time) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	var events []ical.Event
	var err error
	last := now.Add(upcomingWindow)
	for m := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location()); !m.After(last); m = m.AddDate(0, 1, 0) {
		var month []ical.Event
		if month, err = h.icalService.EventsForMonth(ctx, m.Year(), m.Month()); err != nil {
			slog.Error("ical fetch failed", "context", "home page", "error", err.Error())
			break
		}
		events = append(events, month...)
	}

	c := &h.upcomingEvents
	c.mu.Lock()
	defer c.mu.Unlock()
	c.busy = false
	if err != nil {
		c.next = time.Now().Add(upcomingRetry)
		return
	}
	c.events, c.next = events, time.Now().Add(upcomingTTL)
}

// selectUpcoming keeps the events cleared for the home page that have not
// started, soonest first, showing only the next date of a repeating one.
func selectUpcoming(events []ical.Event, now time.Time) []UpcomingEvent {
	var due []ical.Event
	for _, e := range events {
		// Read the start as wall-clock time at the church. Without zone data
		// in the container the parser labels Mountain times as UTC.
		s := e.Start
		e.Start = time.Date(s.Year(), s.Month(), s.Day(), s.Hour(), s.Minute(), 0, 0, now.Location())
		if onHomePage(e) && e.Start.After(now) && e.Start.Before(now.Add(upcomingWindow)) {
			due = append(due, e)
		}
	}
	sort.SliceStable(due, func(i, j int) bool { return due[i].Start.Before(due[j].Start) })

	var out []UpcomingEvent
	seen := map[string]bool{}
	for _, e := range due {
		name := normalizeApostrophe(e.Summary)
		if seen[name] || len(out) == upcomingLimit {
			continue
		}
		seen[name] = true
		u := UpcomingEvent{Summary: e.Summary, Date: e.Start.Format("Monday, January 2")}
		if e.Start.Hour() != 0 || e.Start.Minute() != 0 {
			u.Time = e.Start.Format("3:04 PM")
		}
		out = append(out, u)
	}
	return out
}

func normalizeApostrophe(s string) string {
	return strings.TrimSpace(strings.ReplaceAll(s, "’", "'"))
}

func onHomePage(e ical.Event) bool {
	if homeTagPattern.MatchString(e.Description) {
		return true
	}
	name := normalizeApostrophe(e.Summary)
	for _, allowed := range homeEvents {
		if strings.EqualFold(name, allowed) {
			return true
		}
	}
	return false
}

// churchNow is the current time in Helena. The production image has no zone
// database, so fall back to standard time: at worst an hour off in summer,
// which only matters between 11 PM and midnight.
//
// Do not fix that by embedding time/tzdata: hasConflict in reserve.go compares
// feed times with requested times, and relies on both being labelled UTC.
func churchNow() time.Time {
	loc, err := time.LoadLocation("America/Denver")
	if err != nil {
		loc = time.FixedZone("MST", -7*60*60)
	}
	return time.Now().In(loc)
}

// nextSunday is today if today is Sunday, otherwise the Sunday ahead.
func nextSunday(now time.Time) time.Time {
	return now.AddDate(0, 0, (7-int(now.Weekday()))%7)
}
