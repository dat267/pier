package fixture

import "sync"

type probe struct {
	mu sync.Mutex
	cb func()
}

// Deferred unlock inside a nested block: the lock is held past the block.
func (p *probe) nested(cb func()) {
	{
		p.mu.Lock()
		defer p.mu.Unlock()
	}
	p.cb() // want
}

// The same with a labelled block, which reaches the block through LabeledStmt.
func (p *probe) labelled() {
	var once bool
outer:
	{
		p.mu.Lock()
		defer p.mu.Unlock()
		if !once {
			once = true
			goto outer
		}
	}
	p.cb() // want
}

// A lock inside a loop body with a deferred unlock: still held after the body.
func (p *probe) loop() {
	for {
		{
			p.mu.Lock()
			defer p.mu.Unlock()
			break
		}
	}
	p.cb() // want
}
