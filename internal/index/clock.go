package index

import (
	"errors"
	"sync"
	"sync/atomic"

	"github.com/chronodb-oss/chronodb/internal/core"
)

// ErrFutureAsOf is returned when a read asks for a transaction time that has not happened yet.
// Its result could still change, so it has no answer.
var ErrFutureAsOf = errors.New("index: as_of is in the future")

// commitClock issues strictly increasing commit times, even if the wall clock steps back.
type commitClock struct {
	writer *sync.Mutex  // held for the whole of every write
	last   int64        // greatest time issued or promised to a reader; guarded by writer
	stable atomic.Int64 // every write at or before this time is visible, and no more will come
}

// next issues the commit time for one write. The writer lock must be held until the write is
// visible to readers; done then publishes it.
func (c *commitClock) next() int64 {
	c.last = max(core.NowCommitTime(), c.last+1)
	return c.last
}

func (c *commitClock) done() { c.stable.Store(c.last) }

// settle returns once the state as of asOf is final, so that repeating a read at asOf always
// gives the same answer. Times before the latest finished write need no lock.
func (c *commitClock) settle(asOf int64) error {
	if asOf <= c.stable.Load() {
		return nil
	}
	c.writer.Lock()
	defer c.writer.Unlock()
	if asOf > max(core.NowCommitTime(), c.last) {
		return ErrFutureAsOf
	}
	c.last = max(c.last, asOf)
	c.done()
	return nil
}
