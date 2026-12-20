package cli

import (
	"fmt"
	"sync/atomic"
	"time"
)

type turnActivity struct {
	started    time.Time
	phase      atomic.Value
	stop, done chan struct{}
}

func (r *REPL) setPhase(label string) {
	if r != nil && r.activity != nil {
		r.activity.phase.Store(label)
	}
}

func (r *REPL) startActivity(started time.Time) {
	if !r.term.TTY() {
		return
	}
	a := &turnActivity{started: started, stop: make(chan struct{}), done: make(chan struct{})}
	r.activity = a
	r.setPhase("思考中…")
	docked := r.docked()
	go func() {
		defer close(a.done)
		ticker := time.NewTicker(120 * time.Millisecond)
		defer ticker.Stop()
		frames := []rune("⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏")
		for i := 0; ; i++ {
			select {
			case <-a.stop:
				if docked {
					r.term.ShowActivity("")
				} else {
					r.sp.SetStatusLine("")
				}
				return
			case <-ticker.C:
				label := fmt.Sprintf("%s (%.1fs)", a.phase.Load(), time.Since(a.started).Seconds())
				if docked {
					r.term.ShowActivity(fmt.Sprintf("%c %s · Ctrl+C 中断", frames[i%len(frames)], label))
				} else {
					r.sp.ShowWaiting(label)
				}
			}
		}
	}()
}

func (r *REPL) stopActivity() {
	if r == nil || r.activity == nil {
		return
	}
	close(r.activity.stop)
	<-r.activity.done
	r.activity = nil
}
