package tools

import (
	"errors"
	"math"
	"sync"
)

// ErrReadBudget means the job has read its allowance.
var ErrReadBudget = errors.New("tools: the job's read budget is used up")

// ReadBudget counts the bytes one job may still read. A nil *ReadBudget means
// no cap.
type ReadBudget struct {
	mu          sync.Mutex
	limit, used int64
	// verdicts remembers, by path and ETag, documents whose conversion
	// said the file is unreadable or not a document: a re-read answers at
	// once. failed counts failed conversions (timeouts included).
	verdicts map[string]error
	failed   int
	// converted counts conversions started
	converted int
	// ocrPages counts the pages sent to text recognition
	ocrPages int
}

// maxVerdicts caps the remembered verdicts of one job.
const maxVerdicts = 256

// NewReadBudget returns a budget of limit bytes.
func NewReadBudget(limit int64) *ReadBudget { return &ReadBudget{limit: limit} }

// Remaining returns how many bytes may still be read.
func (b *ReadBudget) Remaining() int64 {
	if b == nil {
		return math.MaxInt64
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.limit - b.used
}

// Take reserves n bytes or fails with ErrReadBudget, taking nothing.
func (b *ReadBudget) Take(n int64) error {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if n < 0 || n > b.limit-b.used {
		return ErrReadBudget
	}
	b.used += n
	return nil
}

// Charge takes up to n bytes, as many as remain (for work that cannot be
// refused after it was done, such as a failed conversion).
func (b *ReadBudget) Charge(n int64) {
	if b == nil || n <= 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.used += min(n, b.limit-b.used)
}

// verdict returns the remembered verdict on a document version.
func (b *ReadBudget) verdict(key string) (error, bool) {
	if b == nil {
		return nil, false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	err, ok := b.verdicts[key]
	return err, ok
}

// remember records the verdict on a document version.
func (b *ReadBudget) remember(key string, verdict error) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.verdicts == nil {
		b.verdicts = map[string]error{}
	}
	if len(b.verdicts) < maxVerdicts {
		b.verdicts[key] = verdict
	}
}

// fail counts a failed conversion and charges n bytes of it (as many as
// remain).
func (b *ReadBudget) fail(n int64) {
	if b == nil {
		return
	}
	b.mu.Lock()
	b.failed++
	b.mu.Unlock()
	b.Charge(n)
}

// failures returns the number of failed conversions.
func (b *ReadBudget) failures() int {
	if b == nil {
		return 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.failed
}

// startConversion counts a conversion if fewer than max were started.
func (b *ReadBudget) startConversion(max int) bool {
	if b == nil {
		return true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.converted >= max {
		return false
	}
	b.converted++
	return true
}

// endConversion takes back a conversion that never ran.
func (b *ReadBudget) endConversion() {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.converted = max(0, b.converted-1)
}

// conversions returns the number of conversions started.
func (b *ReadBudget) conversions() int {
	if b == nil {
		return 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.converted
}
