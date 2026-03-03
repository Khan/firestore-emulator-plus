package emulator

import (
	"bytes"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
)

// prefixWriter prefixes each line written to it with a fixed string.
// It supports two kinds of substring watchers:
//   - A passive watcher (seenSubstr/seenOnce) that is always active and records
//     whether a given substring has ever appeared.
//   - An active trigger (trigger/triggerCh) that closes triggerCh the first
//     time the substring appears, but only after activateTrigger is called.
type prefixWriter struct {
	prefix    string
	w         io.Writer
	buf       []byte
	seenSubstr string
	seenOnce   sync.Once
	seenCh     chan struct{}
	trigger   string
	triggerCh chan struct{}
	scanning  atomic.Bool
	once      sync.Once
}

// seen reports whether seenSubstr has been observed in any line so far.
func (p *prefixWriter) seen() bool {
	select {
	case <-p.seenCh:
		return true
	default:
		return false
	}
}

func (p *prefixWriter) activateTrigger() {
	p.scanning.Store(true)
}

func (p *prefixWriter) Write(b []byte) (int, error) {
	p.buf = append(p.buf, b...)
	for {
		idx := bytes.IndexByte(p.buf, '\n')
		if idx < 0 {
			break
		}
		line := p.buf[:idx+1]
		if _, err := fmt.Fprintf(p.w, "%s%s", p.prefix, line); err != nil {
			return 0, err
		}
		if p.seenSubstr != "" && bytes.Contains(line, []byte(p.seenSubstr)) {
			p.seenOnce.Do(func() { close(p.seenCh) })
		}
		if p.trigger != "" && p.scanning.Load() && bytes.Contains(line, []byte(p.trigger)) {
			p.once.Do(func() { close(p.triggerCh) })
		}
		p.buf = p.buf[idx+1:]
	}
	return len(b), nil
}
