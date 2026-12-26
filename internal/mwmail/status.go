package mwmail

import (
	"os"
	"path/filepath"
	"strings"
	"time"
)

// State is what the running listener says about itself.
type State struct {
	Listening bool
	Err       string // why it stopped or never started; "" while it runs
}

// State reports whether the listener accepts mail right now.
func (s *Server) State() State {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	return s.state
}

func (s *Server) setState(st State) {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	s.state = st
}

// Capture is one archived message.
type Capture struct {
	File    string
	Subject string
	At      time.Time // when it arrived
}

// Summary is what the archive says about recent mail.
type Summary struct {
	Newest time.Time // arrival of the newest message, zero when there is none
	// Unread are the messages no complete fill could be read from, so nothing
	// was booked for them. MotiveWave's own test mail is not one.
	Unread []Capture
	// Unbooked are the messages with no recorded outcome: booking them failed.
	// The next start tries them again.
	Unbooked []Capture
}

// Summarize reads the archive in dir. Unread and Unbooked cover the messages
// that arrived at or after since and before until (a message still being
// processed has no outcome yet). A missing directory is an empty archive.
func Summarize(dir string, since, until time.Time) (Summary, error) {
	var sum Summary
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return sum, nil
	}
	if err != nil {
		return sum, err
	}
	last, err := lastOutcomes(dir)
	if err != nil {
		return sum, err
	}
	// Names start with the arrival time, so the newest are at the end.
	for i := len(entries) - 1; i >= 0; i-- {
		name := entries[i].Name()
		hash := hashFromName(name)
		if hash == "" || entries[i].IsDir() {
			continue
		}
		at, err := time.Parse("20060102T150405.000000000Z", strings.TrimSuffix(name, "_"+hash+".eml"))
		if err != nil {
			continue
		}
		if sum.Newest.IsZero() {
			sum.Newest = at
		}
		if at.Before(since) {
			break
		}
		action, done := last[hash]
		if !at.Before(until) || (done && action != "not_ingestable") {
			continue
		}
		c := Capture{File: name, At: at}
		if raw, err := os.ReadFile(filepath.Join(dir, name)); err == nil {
			c.Subject = Parse(raw).Subject
		}
		if done {
			sum.Unread = append(sum.Unread, c)
		} else {
			sum.Unbooked = append(sum.Unbooked, c)
		}
	}
	return sum, nil
}

// lastOutcomes reads the replay journal: the last recorded action per hash (a
// retry appends its new result). No journal yet means no outcomes.
func lastOutcomes(dir string) (map[string]string, error) {
	raw, err := os.ReadFile(filepath.Join(dir, replayJournalName))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	last := map[string]string{}
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && len(fields[0]) == 12 {
			last[fields[0]] = fields[1]
		}
	}
	return last, nil
}
