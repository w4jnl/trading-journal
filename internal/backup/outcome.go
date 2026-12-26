package backup

import (
	"sync"
	"time"
)

// Outcome remembers how the last scheduled run ended, for the status page.
// Its Record is what Options.Report expects.
type Outcome struct {
	mu  sync.Mutex
	at  time.Time
	err error
}

// Record notes the end of a run; nil means it went well.
func (o *Outcome) Record(err error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.at, o.err = time.Now(), err
}

// Last returns when the last run ended and its error. The time is zero while
// none has ended since the server started.
func (o *Outcome) Last() (time.Time, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.at, o.err
}
