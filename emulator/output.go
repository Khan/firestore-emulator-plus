package emulator

import (
	"bytes"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
)

// prefixWriter prefixes each line written to it with a fixed string.
// It can optionally watch for a trigger substring (after activateTrigger is
// called) and close triggerCh the first time a matching line is seen.
type prefixWriter struct {
	prefix    string
	w         io.Writer
	buf       []byte
	trigger   string
	triggerCh chan struct{}
	scanning  atomic.Bool
	once      sync.Once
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
		if p.trigger != "" && p.scanning.Load() && bytes.Contains(line, []byte(p.trigger)) {
			p.once.Do(func() { close(p.triggerCh) })
		}
		p.buf = p.buf[idx+1:]
	}
	return len(b), nil
}
